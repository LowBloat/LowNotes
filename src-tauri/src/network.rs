use std::{
    collections::{HashMap, HashSet},
    path::{Path, PathBuf},
    sync::Arc,
    time::Duration,
};

use anyhow::{bail, Context};
use base64::{engine::general_purpose::STANDARD, Engine};
use iroh::{endpoint::presets, Endpoint, SecretKey};
use iroh_tickets::endpoint::EndpointTicket;
use parking_lot::RwLock;
use serde::{de::DeserializeOwned, Deserialize, Serialize};
use tauri::{AppHandle, Emitter, Manager};
use yrs::{updates::decoder::Decode, GetString, Transact};

use crate::{
    commands::AppState,
    config::{encode_pair_code, AppSettings, PairInvite, PeerConfig},
    crdt::CrdtManager,
    vault::{self, Manifest, NoteMeta},
};

const ALPN: &[u8] = b"lownotes/sync/5";
const METADATA_ALPN: &[u8] = b"lownotes/sync/4";
const IMAGE_ALPN: &[u8] = b"lownotes/sync/3";
const LEGACY_ALPN: &[u8] = b"lownotes/sync/2";
const MAX_PACKET_BYTES: usize = 24 * 1024 * 1024;
/// Unknown endpoints may only send a pairing request, which is tiny.
const MAX_UNAUTHENTICATED_PACKET_BYTES: usize = 16 * 1024;
/// Idle guard for reading one packet; generous enough for 24 MiB over a relay.
const PACKET_READ_TIMEOUT: Duration = Duration::from_secs(180);
/// How long an unknown endpoint may take to send its first packet.
const FIRST_PACKET_TIMEOUT: Duration = Duration::from_secs(30);
/// Concurrent handshakes from endpoints that are not paired yet.
const MAX_PENDING_UNAUTHENTICATED: usize = 16;
const MAX_DEVICE_NAME_CHARS: usize = 64;
/// Upper bound for one reconciliation with a peer.
const SYNC_SESSION_TIMEOUT: Duration = Duration::from_secs(10 * 60);
/// Periodic reconciliation retries an unreachable peer after 1, 2, 4, 8 and
/// then every 15 minutes, instead of every minute.
const BACKOFF_BASE: Duration = Duration::from_secs(60);
const BACKOFF_MAX: Duration = Duration::from_secs(15 * 60);
/// A live connection from a paired device stays open this long without traffic.
const LIVE_IDLE_TIMEOUT: Duration = Duration::from_secs(60);

/// Live collaboration reuses one connection per peer and opens a stream per
/// message, instead of a full connection handshake per keystroke or cursor move.
#[derive(Clone, Default)]
struct LiveConnections(
    Arc<
        parking_lot::Mutex<
            HashMap<String, Arc<tokio::sync::Mutex<Option<iroh::endpoint::Connection>>>>,
        >,
    >,
);

impl LiveConnections {
    async fn connection(
        &self,
        endpoint: &Endpoint,
        peer: &PeerConfig,
        fresh: bool,
    ) -> anyhow::Result<iroh::endpoint::Connection> {
        let slot = self
            .0
            .lock()
            .entry(peer.endpoint_id.clone())
            .or_default()
            .clone();
        let mut cached = slot.lock().await;
        if !fresh {
            if let Some(connection) = cached.as_ref().filter(|c| c.close_reason().is_none()) {
                return Ok(connection.clone());
            }
        }
        let addr = peer.endpoint_addr()?;
        let connection = match endpoint.connect(addr.clone(), ALPN).await {
            Ok(connection) => connection,
            Err(_) => endpoint.connect(addr, LEGACY_ALPN).await?,
        };
        *cached = Some(connection.clone());
        Ok(connection)
    }
}

/// Sends one live packet on the peer's cached connection, reconnecting once
/// when it was closed (older peers close after every packet).
async fn send_live(
    endpoint: &Endpoint,
    live: &LiveConnections,
    peer: &PeerConfig,
    packet_for: impl Fn(&[u8]) -> anyhow::Result<Packet>,
) -> anyhow::Result<()> {
    let mut last_error = None;
    for fresh in [false, true] {
        let connection = live.connection(endpoint, peer, fresh).await?;
        let packet = packet_for(connection.alpn())?;
        let sent = async {
            let (mut send, _) = connection.open_bi().await?;
            send_packet(&mut send, &packet).await?;
            send.finish()?;
            // Confirms delivery before reporting success; a closed connection errors here.
            tokio::time::timeout(Duration::from_secs(2), send.stopped())
                .await
                .ok()
                .transpose()?;
            anyhow::Ok(())
        }
        .await;
        match sent {
            Ok(()) => return Ok(()),
            Err(error) => last_error = Some(error),
        }
    }
    Err(last_error.unwrap_or_else(|| anyhow::anyhow!("errors.syncFailed")))
}

/// Within one batch of queued commands, only the newest live update per note
/// matters: CRDT broadcasts carry the full state and presence replaces the
/// previous one. Other commands keep their order.
fn coalesce_live(commands: Vec<NetworkCommand>) -> Vec<NetworkCommand> {
    let mut last_crdt = HashMap::new();
    let mut last_awareness = HashMap::new();
    for (index, command) in commands.iter().enumerate() {
        match command {
            NetworkCommand::BroadcastCrdt { note_path, .. } => {
                last_crdt.insert(note_path.clone(), index);
            }
            NetworkCommand::BroadcastAwareness { note_path, .. } => {
                last_awareness.insert(note_path.clone(), index);
            }
            _ => {}
        }
    }
    commands
        .into_iter()
        .enumerate()
        .filter(|(index, command)| match command {
            NetworkCommand::BroadcastCrdt { note_path, .. } => {
                last_crdt.get(note_path) == Some(index)
            }
            NetworkCommand::BroadcastAwareness { note_path, .. } => {
                last_awareness.get(note_path) == Some(index)
            }
            _ => true,
        })
        .map(|(_, command)| command)
        .collect()
}

/// After this many failures with the remembered protocol, try the full ladder again.
const REMEMBERED_ALPN_ATTEMPTS: u32 = 3;

#[derive(Default)]
struct PeerSyncState {
    failures: u32,
    retry_at: Option<std::time::Instant>,
    alpn: Option<&'static [u8]>,
    /// Consecutive successful syncs that changed nothing.
    quiet: u32,
}

/// The periodic pass slows down for a peer whose syncs keep finding nothing to
/// exchange: 1, 2, 4, 8 and then every 10 minutes. Local edits, incoming
/// connections and "Sync now" bring it back to every minute.
const QUIET_MAX: Duration = Duration::from_secs(10 * 60);

/// Per-peer reconciliation state shared by every sync trigger: which peers
/// are being synchronized, their backoff, and the protocol each one speaks.
#[derive(Clone, Default)]
pub(crate) struct SyncTracker(
    Arc<parking_lot::Mutex<(HashSet<String>, HashMap<String, PeerSyncState>)>>,
);

impl SyncTracker {
    /// Claims the peer for one sync; false when a sync is already running.
    fn begin(&self, peer: &str) -> bool {
        self.0.lock().0.insert(peer.to_owned())
    }

    /// Whether the periodic pass should try this peer now.
    fn due(&self, peer: &str, now: std::time::Instant) -> bool {
        self.0
            .lock()
            .1
            .get(peer)
            .and_then(|state| state.retry_at)
            .is_none_or(|at| now >= at)
    }

    /// The peer reached us or the user asked for a sync: retry immediately.
    fn reset(&self, peer: &str) {
        if let Some(state) = self.0.lock().1.get_mut(peer) {
            state.retry_at = None;
            state.quiet = 0;
        }
    }

    /// A local edit happened: every peer goes back to the one-minute pass so
    /// an update missed by the live broadcast is reconciled quickly.
    fn wake_all(&self) {
        for state in self.0.lock().1.values_mut() {
            if state.failures == 0 {
                state.retry_at = None;
                state.quiet = 0;
            }
        }
    }

    fn preferred_alpn(&self, peer: &str) -> Option<&'static [u8]> {
        self.0.lock().1.get(peer).and_then(|state| state.alpn)
    }

    fn succeeded(&self, peer: &str, alpn: &'static [u8], changed: usize, now: std::time::Instant) {
        let mut guard = self.0.lock();
        guard.0.remove(peer);
        let quiet = match guard.1.get(peer) {
            Some(state) if changed == 0 => state.quiet.saturating_add(1),
            _ if changed == 0 => 1,
            _ => 0,
        };
        let retry_at =
            (quiet > 0).then(|| now + (BACKOFF_BASE * (1u32 << (quiet - 1).min(4))).min(QUIET_MAX));
        guard.1.insert(
            peer.to_owned(),
            PeerSyncState {
                failures: 0,
                retry_at,
                alpn: Some(alpn),
                quiet,
            },
        );
    }

    /// Records a failure and schedules the next periodic attempt. Returns true
    /// only for the first failure of a streak, so an offline peer produces one
    /// notice instead of one per minute.
    fn failed(&self, peer: &str, now: std::time::Instant) -> bool {
        let mut guard = self.0.lock();
        guard.0.remove(peer);
        let state = guard.1.entry(peer.to_owned()).or_default();
        state.failures = state.failures.saturating_add(1);
        let factor = 1u32 << (state.failures - 1).min(4);
        state.retry_at = Some(now + (BACKOFF_BASE * factor).min(BACKOFF_MAX));
        if state.failures >= REMEMBERED_ALPN_ATTEMPTS {
            state.alpn = None;
        }
        state.failures == 1
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PairInfo {
    pub pair_code: String,
    pub endpoint_id: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(tag = "type")]
pub enum NetworkEventPayload {
    Ready {
        pair_code: String,
        endpoint_id: String,
    },
    Syncing {
        peer: String,
    },
    Synced {
        peer: String,
        changed: usize,
        direct: Option<bool>,
    },
    PairRequested {
        request_id: String,
        peer: PeerConfig,
    },
    PairApproved {
        peer: PeerConfig,
    },
    PairRejected {
        peer: String,
    },
    RemoteCrdtUpdate {
        note_path: String,
        update: Vec<u8>,
    },
    Conflict {
        note_path: String,
        conflict_path: String,
    },
    RemoteAwareness {
        note_path: String,
        update: Vec<u8>,
    },
    Error {
        peer: Option<String>,
        message: String,
    },
}

#[derive(Debug, Serialize, Deserialize)]
pub enum Packet {
    PairRequest {
        token: String,
        requester: PeerConfig,
    },
    PairDecision {
        accepted: bool,
        responder: Option<PeerConfig>,
    },
    Manifest(Manifest),
    Catalog(crate::catalog::Catalog),
    IdentifiedPut {
        entry_id: String,
        meta: NoteMeta,
        content_base64: String,
    },
    Put {
        meta: NoteMeta,
        content: Vec<u8>,
    },
    ImagePut {
        meta: NoteMeta,
        content_base64: String,
    },
    JsonPut {
        meta: NoteMeta,
        content: serde_json::Value,
    },
    Request {
        path: String,
    },
    CrdtUpdate {
        note_path: String,
        update: Vec<u8>,
    },
    IdentifiedCrdt {
        entry_id: String,
        note_path: String,
        update_base64: String,
    },
    Awareness {
        note_path: String,
        update: Vec<u8>,
    },
    Delete {
        path: String,
    },
    Done,
}

enum NetworkCommand {
    SyncNow,
    RequestPair(PairInvite),
    AnswerPair { request_id: String, accept: bool },
    BroadcastCrdt { note_path: String, update: Vec<u8> },
    BroadcastAwareness { note_path: String, update: Vec<u8> },
    RepublishPairCode,
    Shutdown(std::sync::mpsc::Sender<()>),
}

#[derive(Clone)]
pub struct NetworkIdentity {
    pub device_name: String,
    pub secret_key: SecretKey,
    pub pairing_token: String,
    pub vault_id: String,
    pub vault_name: String,
}

pub struct NetworkService {
    peers: Arc<RwLock<Vec<PeerConfig>>>,
    commands: tokio::sync::mpsc::UnboundedSender<NetworkCommand>,
    pair_info: Arc<RwLock<Option<PairInfo>>>,
    pairing_token: Arc<RwLock<String>>,
}

impl NetworkService {
    pub fn start(
        vault: PathBuf,
        identity: NetworkIdentity,
        initial_peers: Vec<PeerConfig>,
        app: AppHandle,
        settings: Arc<RwLock<AppSettings>>,
    ) -> Self {
        let peers = Arc::new(RwLock::new(initial_peers));
        let worker_peers = peers.clone();
        let (command_tx, command_rx) = tokio::sync::mpsc::unbounded_channel();
        let pair_info = Arc::new(RwLock::new(None::<PairInfo>));
        let worker_pair_info = pair_info.clone();
        let worker_settings = settings.clone();
        let pairing_token = Arc::new(RwLock::new(identity.pairing_token.clone()));
        let worker_token = pairing_token.clone();

        std::thread::Builder::new()
            .name("lownotes-network".to_owned())
            .spawn(move || {
                let runtime = tokio::runtime::Builder::new_multi_thread()
                    .enable_all()
                    .worker_threads(2)
                    .thread_name("lownotes-io")
                    .build();

                match runtime {
                    Ok(rt) => {
                        if let Err(err) = rt.block_on(run_network(
                            vault,
                            identity,
                            worker_token,
                            worker_peers,
                            worker_pair_info,
                            command_rx,
                            app.clone(),
                            worker_settings,
                        )) {
                            tracing::error!("[p2p] network unavailable: {err:#}");
                            let _ = app.emit(
                                "p2p:error",
                                NetworkEventPayload::Error {
                                    peer: None,
                                    message: "errors.networkUnavailable".to_string(),
                                },
                            );
                        }
                    }
                    Err(err) => {
                        tracing::error!("[p2p] failed to create network runtime: {err}");
                        let _ = app.emit(
                            "p2p:error",
                            NetworkEventPayload::Error {
                                peer: None,
                                message: "errors.networkRuntime".to_string(),
                            },
                        );
                    }
                }
            })
            .expect("failed to spawn network thread");

        Self {
            peers,
            commands: command_tx,
            pair_info,
            pairing_token,
        }
    }

    /// Close the endpoint and stop the service, waiting up to `timeout`. A new
    /// service for the same vault can then bind the same key safely.
    pub fn shutdown(&self, timeout: Duration) {
        let (tx, rx) = std::sync::mpsc::channel();
        if self.commands.send(NetworkCommand::Shutdown(tx)).is_ok() {
            let _ = rx.recv_timeout(timeout);
        }
    }

    /// Replace the token embedded in pair codes and publish a new code. Codes
    /// shared before the change can no longer start a pairing.
    pub fn set_pairing_token(&self, token: String) {
        *self.pairing_token.write() = token;
        let _ = self.commands.send(NetworkCommand::RepublishPairCode);
    }

    pub fn pair_info(&self) -> Option<PairInfo> {
        self.pair_info.read().clone()
    }

    pub fn update_peers(&self, peers: Vec<PeerConfig>) {
        *self.peers.write() = peers;
    }

    pub fn sync_now(&self) {
        let _ = self.commands.send(NetworkCommand::SyncNow);
    }

    pub fn request_pair(&self, invite: PairInvite) {
        let _ = self.commands.send(NetworkCommand::RequestPair(invite));
    }

    pub fn answer_pair(&self, request_id: String, accept: bool) {
        let _ = self
            .commands
            .send(NetworkCommand::AnswerPair { request_id, accept });
    }

    pub fn broadcast_crdt_update(&self, note_path: String, update: Vec<u8>) {
        let _ = self
            .commands
            .send(NetworkCommand::BroadcastCrdt { note_path, update });
    }

    pub fn broadcast_awareness(&self, note_path: String, update: Vec<u8>) {
        let _ = self
            .commands
            .send(NetworkCommand::BroadcastAwareness { note_path, update });
    }
}

async fn run_network(
    vault: PathBuf,
    identity: NetworkIdentity,
    pairing_token: Arc<RwLock<String>>,
    peers: Arc<RwLock<Vec<PeerConfig>>>,
    pair_info: Arc<RwLock<Option<PairInfo>>>,
    mut commands: tokio::sync::mpsc::UnboundedReceiver<NetworkCommand>,
    app: AppHandle,
    settings: Arc<RwLock<AppSettings>>,
) -> anyhow::Result<()> {
    let endpoint = Endpoint::builder(presets::N0)
        .secret_key(identity.secret_key.clone())
        .alpns(vec![
            ALPN.to_vec(),
            METADATA_ALPN.to_vec(),
            IMAGE_ALPN.to_vec(),
            LEGACY_ALPN.to_vec(),
        ])
        .bind()
        .await?;

    publish_pair_code(
        &endpoint,
        &identity,
        &pairing_token.read(),
        &app,
        &pair_info,
    );

    let online_ep = endpoint.clone();
    let online_id = identity.clone();
    let online_app = app.clone();
    let online_pair_info = pair_info.clone();
    let online_token = pairing_token.clone();
    tokio::spawn(async move {
        let _ = tokio::time::timeout(Duration::from_secs(10), online_ep.online()).await;
        let token = online_token.read().clone();
        publish_pair_code(
            &online_ep,
            &online_id,
            &token,
            &online_app,
            &online_pair_info,
        );
    });

    let sync_in_flight = SyncTracker::default();

    // Periodic reconciliation: keep vaults converged even after restarts or
    // missed CRDT broadcasts while a peer was offline.
    let tick_ep = endpoint.clone();
    let tick_vault = vault.clone();
    let tick_peers = peers.clone();
    let tick_app = app.clone();
    let tick_in_flight = sync_in_flight.clone();
    tokio::spawn(async move {
        let mut interval = tokio::time::interval(Duration::from_secs(60));
        interval.tick().await;
        loop {
            interval.tick().await;
            let known: Vec<PeerConfig> = tick_peers.read().clone();
            let now = std::time::Instant::now();
            for peer in known
                .into_iter()
                .filter(|peer| tick_in_flight.due(&peer.endpoint_id, now))
            {
                spawn_sync(
                    tick_ep.clone(),
                    tick_vault.clone(),
                    peer,
                    tick_app.clone(),
                    tick_in_flight.clone(),
                );
            }
        }
    });

    let pending_answers = Arc::new(tokio::sync::Mutex::new(HashMap::<
        String,
        tokio::sync::oneshot::Sender<bool>,
    >::new()));

    // Accept loop
    let accept_ep = endpoint.clone();
    let accept_peers = peers.clone();
    let accept_app = app.clone();
    let accept_vault = vault.clone();
    let accept_token = pairing_token.clone();
    let accept_pair_info = pair_info.clone();
    let unauthenticated = Arc::new(tokio::sync::Semaphore::new(MAX_PENDING_UNAUTHENTICATED));
    let accept_answers = pending_answers.clone();
    let accept_ident = identity.clone();
    let accept_settings = settings.clone();
    let accept_sync = sync_in_flight.clone();
    tokio::spawn(async move {
        while let Some(incoming) = accept_ep.accept().await {
            let p_peers = accept_peers.clone();
            let p_app = accept_app.clone();
            let p_vault = accept_vault.clone();
            let p_token = accept_token.clone();
            let p_answers = accept_answers.clone();
            let p_ident = accept_ident.clone();
            let p_settings = accept_settings.clone();
            let p_sync = accept_sync.clone();
            let p_pair_info = accept_pair_info.clone();
            let p_unauthenticated = unauthenticated.clone();

            let p_ep = accept_ep.clone();
            tokio::spawn(async move {
                let res = handle_incoming_connection(
                    p_ep,
                    incoming,
                    p_peers,
                    p_app,
                    p_vault,
                    p_token,
                    p_answers,
                    p_ident,
                    p_settings,
                    p_sync,
                    p_pair_info,
                    p_unauthenticated,
                )
                .await;
                if let Err(e) = res {
                    tracing::debug!("[p2p] incoming connection ended: {e:#}");
                }
            });
        }
    });

    // Reconcile immediately after a restart; the periodic pass remains a
    // fallback for peers that were unavailable at launch.
    for peer in peers.read().clone() {
        spawn_sync(
            endpoint.clone(),
            vault.clone(),
            peer,
            app.clone(),
            sync_in_flight.clone(),
        );
    }

    // Command loop
    let pair_in_flight = Arc::new(parking_lot::Mutex::new(HashSet::<String>::new()));

    let live = LiveConnections::default();

    'commands: while let Some(first) = commands.recv().await {
        // Drain what is already queued so bursts of keystrokes and cursor moves
        // become one message per note.
        let mut batch = vec![first];
        while let Ok(next) = commands.try_recv() {
            batch.push(next);
        }
        for cmd in coalesce_live(batch) {
            match cmd {
                NetworkCommand::SyncNow => {
                    let known: Vec<PeerConfig> = peers.read().clone();
                    for peer in known {
                        sync_in_flight.reset(&peer.endpoint_id);
                        spawn_sync(
                            endpoint.clone(),
                            vault.clone(),
                            peer,
                            app.clone(),
                            sync_in_flight.clone(),
                        );
                    }
                }
                NetworkCommand::RequestPair(invite) => {
                    let target_id = invite.peer.endpoint_id.clone();
                    let inserted = pair_in_flight.lock().insert(target_id.clone());
                    if !inserted {
                        continue;
                    }
                    let ep = endpoint.clone();
                    let my_peers = peers.clone();
                    let my_app = app.clone();
                    let my_ident = identity.clone();
                    let my_vault = vault.clone();
                    let my_settings = settings.clone();
                    let my_sync = sync_in_flight.clone();
                    let in_flight = pair_in_flight.clone();

                    tokio::spawn(async move {
                        let res = dial_pair(
                            ep,
                            invite,
                            my_ident,
                            my_peers.clone(),
                            my_app.clone(),
                            my_vault,
                            my_settings,
                            my_sync,
                        )
                        .await;
                        in_flight.lock().remove(&target_id);
                        if let Err(e) = res {
                            tracing::warn!("[p2p] pair failed: {e:#}");
                            let _ = my_app.emit(
                                "p2p:error",
                                NetworkEventPayload::Error {
                                    peer: Some(target_id),
                                    message: "errors.pairFailed".to_string(),
                                },
                            );
                        }
                    });
                }
                NetworkCommand::AnswerPair { request_id, accept } => {
                    let mut map = pending_answers.lock().await;
                    if let Some(sender) = map.remove(&request_id) {
                        let _ = sender.send(accept);
                    }
                }
                NetworkCommand::BroadcastCrdt { note_path, update } => {
                    sync_in_flight.wake_all();
                    let snapshot = crate::catalog::resolved(&vault);
                    let entry_id = snapshot.ok().and_then(|entries| {
                        entries
                            .values()
                            .find(|entry| {
                                !entry.deleted() && !entry.is_dir && entry.path == note_path
                            })
                            .map(|entry| entry.id.clone())
                    });
                    let known: Vec<PeerConfig> = peers.read().clone();
                    for peer in known {
                        let ep = endpoint.clone();
                        let n_path = note_path.clone();
                        let u_bytes = update.clone();
                        let id = entry_id.clone();
                        let live = live.clone();
                        tokio::spawn(async move {
                            let _ = send_crdt_to_peer(ep, live, peer, n_path, u_bytes, id).await;
                        });
                    }
                }
                NetworkCommand::BroadcastAwareness { note_path, update } => {
                    let known: Vec<PeerConfig> = peers.read().clone();
                    for peer in known {
                        let ep = endpoint.clone();
                        let n_path = note_path.clone();
                        let u_bytes = update.clone();
                        let live = live.clone();
                        tokio::spawn(async move {
                            let _ = send_awareness_to_peer(ep, live, peer, n_path, u_bytes).await;
                        });
                    }
                }
                NetworkCommand::Shutdown(done) => {
                    // Close connections gracefully before the runtime is dropped.
                    endpoint.close().await;
                    let _ = done.send(());
                    break 'commands;
                }
                NetworkCommand::RepublishPairCode => {
                    let token = pairing_token.read().clone();
                    publish_pair_code(&endpoint, &identity, &token, &app, &pair_info);
                }
            }
        }
    }

    Ok(())
}
fn publish_pair_code(
    endpoint: &Endpoint,
    identity: &NetworkIdentity,
    pairing_token: &str,
    app: &AppHandle,
    pair_info: &Arc<RwLock<Option<PairInfo>>>,
) {
    let addr = endpoint.addr();
    let ticket = EndpointTicket::new(addr);
    let endpoint_id = endpoint.id().to_string();
    let invite = PairInvite {
        peer: PeerConfig {
            name: identity.device_name.clone(),
            endpoint_id: endpoint_id.clone(),
            ticket: ticket.to_string(),
        },
        token: pairing_token.to_owned(),
        vault_id: identity.vault_id.clone(),
        vault_name: identity.vault_name.clone(),
    };
    if let Ok(code) = encode_pair_code(&invite) {
        *pair_info.write() = Some(PairInfo {
            pair_code: code.clone(),
            endpoint_id: endpoint_id.clone(),
        });
        let _ = app.emit(
            "p2p:ready",
            NetworkEventPayload::Ready {
                pair_code: code,
                endpoint_id,
            },
        );
    }
}

/// Runs filesystem and CRDT work from a network task without starving the
/// runtime's two workers: on the multi-threaded runtime the worker hands its
/// other tasks over while this blocks. Single-threaded test runtimes just run it.
fn blocking<T>(work: impl FnOnce() -> T) -> T {
    match tokio::runtime::Handle::try_current().map(|handle| handle.runtime_flavor()) {
        Ok(tokio::runtime::RuntimeFlavor::MultiThread) => tokio::task::block_in_place(work),
        _ => work(),
    }
}

/// Applies a live collaborative update or presence message from a paired
/// device. Returns false for any other packet.
fn handle_live_packet(
    packet: Packet,
    alpn: &[u8],
    vault: &Path,
    app: &AppHandle,
) -> anyhow::Result<bool> {
    match packet {
        Packet::IdentifiedCrdt {
            entry_id,
            note_path,
            update_base64,
        } if alpn == ALPN => {
            if update_base64.len() > MAX_PACKET_BYTES {
                bail!("errors.packetTooLarge");
            }
            let update = STANDARD.decode(update_base64)?;
            let state = app.state::<AppState>();
            if !crate::catalog::resolved(vault)?.contains_key(&entry_id) {
                if let Some(service) = state.network.read().as_ref() {
                    service.sync_now();
                }
            } else {
                apply_identified_update(
                    vault,
                    &entry_id,
                    &note_path,
                    &update,
                    &state.crdt,
                    Some(app),
                )?;
            }
        }
        Packet::CrdtUpdate { note_path, update } => {
            let state = app.state::<AppState>();
            if let Some(entry) = legacy_entry(vault, &note_path)? {
                apply_identified_update(
                    vault,
                    &entry.id,
                    &note_path,
                    &update,
                    &state.crdt,
                    Some(app),
                )?;
                return Ok(true);
            }
            let merged = state.crdt.apply_update(vault, &note_path, &update)?;
            if merged.changed {
                let _ = app.emit(
                    "p2p:crdt-update",
                    NetworkEventPayload::RemoteCrdtUpdate {
                        note_path,
                        update: merged.state,
                    },
                );
            }
        }
        Packet::Awareness { note_path, update } => {
            let _ = app.emit(
                "p2p:awareness",
                NetworkEventPayload::RemoteAwareness { note_path, update },
            );
        }
        _ => return Ok(false),
    }
    Ok(true)
}

async fn handle_incoming_connection(
    endpoint: Endpoint,
    incoming: iroh::endpoint::Incoming,
    peers: Arc<RwLock<Vec<PeerConfig>>>,
    app: AppHandle,
    vault: PathBuf,
    pairing_token: Arc<RwLock<String>>,
    pending_answers: Arc<tokio::sync::Mutex<HashMap<String, tokio::sync::oneshot::Sender<bool>>>>,
    identity: NetworkIdentity,
    settings: Arc<RwLock<AppSettings>>,
    sync_in_flight: SyncTracker,
    pair_info: Arc<RwLock<Option<PairInfo>>>,
    unauthenticated: Arc<tokio::sync::Semaphore>,
) -> anyhow::Result<()> {
    let connection = incoming.await?;
    let remote_id = connection.remote_id();
    let known = peers
        .read()
        .iter()
        .any(|p| p.endpoint_id == remote_id.to_string());
    if known {
        // The peer is reachable again: do not wait for its backoff to expire.
        sync_in_flight.reset(&remote_id.to_string());
    }
    // Unknown endpoints share a small pool of handshake slots and may only send
    // a small pairing request; nothing large is read before authorization.
    let _slot = if known {
        None
    } else {
        match unauthenticated.clone().try_acquire_owned() {
            Ok(permit) => Some(permit),
            Err(_) => {
                connection.close(1u32.into(), b"busy");
                bail!("errors.unauthorizedDevice");
            }
        }
    };
    let (mut send, mut recv) = tokio::time::timeout(FIRST_PACKET_TIMEOUT, connection.accept_bi())
        .await
        .context("errors.unexpectedPacketStart")??;

    let limit = if known {
        MAX_PACKET_BYTES
    } else {
        MAX_UNAUTHENTICATED_PACKET_BYTES
    };
    let packet: Packet = recv_packet_within(&mut recv, limit, FIRST_PACKET_TIMEOUT).await?;
    if !known && !matches!(packet, Packet::PairRequest { .. }) {
        connection.close(1u32.into(), b"unauthorized");
        bail!("errors.unauthorizedDevice");
    }

    match packet {
        Packet::PairRequest { token, requester } => {
            let already_known = known;
            // The connection proves the remote identity; never trust the id
            // written inside the packet.
            let requester = authenticated_requester(&remote_id, requester);
            let current_token = pairing_token.read().clone();
            let (accepted, request_id) = if already_known {
                (true, None)
            } else if requester.is_none() || !tokens_match(&token, &current_token) {
                (false, None)
            } else {
                let req_id = remote_id.to_string();
                let (tx, rx) = tokio::sync::oneshot::channel();
                {
                    let mut lock = pending_answers.lock().await;
                    if let Some(prev) = lock.insert(req_id.clone(), tx) {
                        let _ = prev.send(false);
                    }
                }
                let _ = app.emit(
                    "p2p:pair-requested",
                    NetworkEventPayload::PairRequested {
                        request_id: req_id.clone(),
                        peer: requester.clone().expect("validated requester"),
                    },
                );

                let answer = tokio::time::timeout(Duration::from_secs(120), rx)
                    .await
                    .ok()
                    .and_then(Result::ok)
                    .unwrap_or(false);

                {
                    let mut lock = pending_answers.lock().await;
                    lock.remove(&req_id);
                }
                (answer, Some(req_id))
            };

            let responder_info = if accepted {
                Some(PeerConfig {
                    name: identity.device_name.clone(),
                    endpoint_id: endpoint.id().to_string(),
                    ticket: EndpointTicket::new(endpoint.addr()).to_string(),
                })
            } else {
                None
            };

            send_packet(
                &mut send,
                &Packet::PairDecision {
                    accepted,
                    responder: responder_info,
                },
            )
            .await?;
            send.finish()?;
            let _ = tokio::time::timeout(Duration::from_secs(5), send.stopped()).await;

            if let (true, false, Some(requester)) = (accepted, already_known, requester) {
                peers.write().push(requester.clone());
                persist_peer(&settings, &identity.vault_id, &requester);
                // A code is good for one pairing: rotate it so a copy that was
                // shared or seen elsewhere cannot enrol another device.
                if let Some(next) = rotate_pairing_token(&settings, &identity.vault_id) {
                    *pairing_token.write() = next.clone();
                    publish_pair_code(&endpoint, &identity, &next, &app, &pair_info);
                }
                let _ = app.emit(
                    "p2p:pair-approved",
                    NetworkEventPayload::PairApproved {
                        peer: requester.clone(),
                    },
                );
                spawn_sync(
                    endpoint.clone(),
                    vault.clone(),
                    requester.clone(),
                    app.clone(),
                    sync_in_flight.clone(),
                );
            } else if !accepted {
                if let Some(r_id) = request_id {
                    let _ = app.emit(
                        "p2p:pair-rejected",
                        NetworkEventPayload::PairRejected { peer: r_id },
                    );
                }
            }
            connection.close(0u32.into(), b"pair complete");
        }
        Packet::Catalog(remote) if connection.alpn() == ALPN => {
            let peer = peers
                .read()
                .iter()
                .find(|peer| peer.endpoint_id == remote_id.to_string())
                .cloned()
                .context("errors.unauthorizedDevice")?;
            let manager = app.state::<AppState>().crdt.clone();
            let changed_structure = serve_catalog(
                &mut send,
                &mut recv,
                &vault,
                &remote,
                &manager,
                &endpoint.id().to_string(),
            )
            .await?;
            let Packet::Manifest(remote_manifest) = recv_packet(&mut recv).await? else {
                bail!("errors.unexpectedPacketSync");
            };
            let changed = serve_sync_core(
                &mut send,
                &mut recv,
                &vault,
                remote_manifest,
                Some(&app),
                true,
                true,
                true,
            )
            .await?;
            let direct = connection_is_direct(&connection);
            connection.close(0u32.into(), b"sync complete");
            let _ = app.emit(
                "p2p:synced",
                NetworkEventPayload::Synced {
                    peer: peer.name,
                    changed: changed + changed_structure,
                    direct,
                },
            );
        }
        Packet::Manifest(remote_manifest) if connection.alpn() != ALPN => {
            let peer = peers
                .read()
                .iter()
                .find(|p| p.endpoint_id == remote_id.to_string())
                .cloned()
                .context("errors.unauthorizedDevice")?;

            let changed = serve_sync(
                &mut send,
                &mut recv,
                &vault,
                remote_manifest,
                Some(&app),
                connection.alpn() != LEGACY_ALPN,
                connection.alpn() == METADATA_ALPN,
            )
            .await?;
            connection.close(0u32.into(), b"sync complete");

            let direct = connection_is_direct(&connection);
            let _ = app.emit(
                "p2p:synced",
                NetworkEventPayload::Synced {
                    peer: peer.name,
                    changed,
                    direct,
                },
            );
        }
        packet @ (Packet::IdentifiedCrdt { .. }
        | Packet::CrdtUpdate { .. }
        | Packet::Awareness { .. }) => {
            // Only paired devices get here: unknown endpoints may only send a pairing request.
            let alpn = connection.alpn().to_vec();
            if !blocking(|| handle_live_packet(packet, &alpn, &vault, &app))? {
                bail!("errors.unexpectedPacketStart");
            }
            // Current senders keep the connection open and send each later
            // update on a new stream; older ones simply close it.
            while let Ok(Ok((_send, mut recv))) =
                tokio::time::timeout(LIVE_IDLE_TIMEOUT, connection.accept_bi()).await
            {
                let Ok(packet) = recv_packet::<Packet>(&mut recv).await else {
                    break;
                };
                match blocking(|| handle_live_packet(packet, &alpn, &vault, &app)) {
                    Ok(true) => {}
                    Ok(false) => break,
                    Err(error) => tracing::debug!("[p2p] live update not applied: {error:#}"),
                }
            }
        }
        Packet::Delete { path } => {
            let is_peer = peers
                .read()
                .iter()
                .any(|p| p.endpoint_id == remote_id.to_string());
            if is_peer {
                let manager = app.state::<AppState>().crdt.clone();
                let changed = crate::catalog_sync::delete_legacy(
                    &vault,
                    &path,
                    &manager,
                    &endpoint.id().to_string(),
                )?;
                let _ = app.emit(
                    "p2p:synced",
                    NetworkEventPayload::Synced {
                        peer: remote_id.to_string(),
                        changed: usize::from(changed),
                        direct: None,
                    },
                );
            }
        }
        _ => bail!("errors.unexpectedPacketStart"),
    }

    Ok(())
}

async fn dial_pair(
    endpoint: Endpoint,
    invite: PairInvite,
    identity: NetworkIdentity,
    peers: Arc<RwLock<Vec<PeerConfig>>>,
    app: AppHandle,
    vault: PathBuf,
    settings: Arc<RwLock<AppSettings>>,
    sync_in_flight: SyncTracker,
) -> anyhow::Result<()> {
    let addr = invite.peer.endpoint_addr()?;
    let connection = endpoint.connect(addr, LEGACY_ALPN).await?;
    let (mut send, mut recv) = connection.open_bi().await?;

    let my_requester = PeerConfig {
        name: identity.device_name,
        endpoint_id: endpoint.id().to_string(),
        ticket: EndpointTicket::new(endpoint.addr()).to_string(),
    };

    send_packet(
        &mut send,
        &Packet::PairRequest {
            token: invite.token,
            requester: my_requester,
        },
    )
    .await?;

    let response: Packet = tokio::time::timeout(Duration::from_secs(120), recv_packet(&mut recv))
        .await
        .context("errors.pairTimeout")??;

    match response {
        Packet::PairDecision {
            accepted: true,
            responder,
        } => {
            // Prefer the fresh ticket sent by the responder (includes relay
            // addresses discovered after the invite code was generated).
            let peer = responder.unwrap_or(invite.peer);
            peers.write().push(peer.clone());
            persist_peer(&settings, &identity.vault_id, &peer);
            let _ = app.emit(
                "p2p:pair-approved",
                NetworkEventPayload::PairApproved { peer: peer.clone() },
            );
            spawn_sync(
                endpoint.clone(),
                vault.clone(),
                peer.clone(),
                app.clone(),
                sync_in_flight.clone(),
            );
            connection.close(0u32.into(), b"paired");
            Ok(())
        }
        Packet::PairDecision {
            accepted: false, ..
        } => {
            bail!("errors.pairRejected");
        }
        _ => bail!("errors.invalidPairResponse"),
    }
}

fn persist_peer(settings: &Arc<RwLock<AppSettings>>, vault_id: &str, peer: &PeerConfig) {
    let mut s = settings.write();
    if let Some(vault) = s.vaults.iter_mut().find(|v| v.id == vault_id) {
        if !vault
            .peers
            .iter()
            .any(|p| p.endpoint_id == peer.endpoint_id)
        {
            vault.peers.push(peer.clone());
            if let Err(error) = s.save() {
                // The peer stays in memory for this session; it must pair again after a restart.
                tracing::error!(
                    "[p2p] could not save paired device {}: {error:#}",
                    peer.name
                );
            }
        }
    }
}

fn spawn_sync(
    endpoint: Endpoint,
    vault: PathBuf,
    peer: PeerConfig,
    app: AppHandle,
    in_flight: SyncTracker,
) {
    let target = peer.endpoint_id.clone();
    if !in_flight.begin(&target) {
        return;
    }

    tokio::spawn(async move {
        let _ = app.emit(
            "p2p:syncing",
            NetworkEventPayload::Syncing {
                peer: peer.name.clone(),
            },
        );

        let preferred = in_flight.preferred_alpn(&target);
        let res = match tokio::time::timeout(
            SYNC_SESSION_TIMEOUT,
            dial_sync_with(
                endpoint.clone(),
                vault.clone(),
                peer.clone(),
                Some(&app),
                preferred,
            ),
        )
        .await
        {
            Ok(result) => result,
            Err(_) => Err(anyhow::anyhow!("errors.syncFailed")),
        };

        match res {
            Ok(((changed, direct, conflict_created), alpn)) => {
                in_flight.succeeded(&target, alpn, changed, std::time::Instant::now());
                let _ = app.emit(
                    "p2p:synced",
                    NetworkEventPayload::Synced {
                        peer: peer.name.clone(),
                        changed,
                        direct,
                    },
                );
                // The conflict copy was created after this pass's manifest.
                // Send it to the other computer without waiting for the tick.
                if conflict_created {
                    spawn_sync(endpoint, vault, peer, app, in_flight);
                }
            }
            Err(e) => {
                tracing::warn!("[p2p] sync with {} failed: {e:#}", peer.name);
                if in_flight.failed(&target, std::time::Instant::now()) {
                    let _ = app.emit(
                        "p2p:error",
                        NetworkEventPayload::Error {
                            peer: Some(peer.name),
                            message: "errors.syncFailed".to_string(),
                        },
                    );
                }
            }
        }
    });
}

#[cfg(test)]
async fn dial_sync(
    endpoint: Endpoint,
    vault: PathBuf,
    peer: PeerConfig,
    app: Option<&AppHandle>,
) -> anyhow::Result<(usize, Option<bool>, bool)> {
    dial_sync_with(endpoint, vault, peer, app, None)
        .await
        .map(|(result, _)| result)
}

fn known_alpn(alpn: &[u8]) -> &'static [u8] {
    [ALPN, METADATA_ALPN, IMAGE_ALPN]
        .into_iter()
        .find(|known| *known == alpn)
        .unwrap_or(LEGACY_ALPN)
}

/// Connect with the protocol the peer spoke last time; without one, try every
/// version from newest to oldest. Remembering it avoids up to three extra
/// connection attempts per sync with an offline or older peer.
async fn connect_sync(
    endpoint: &Endpoint,
    addr: iroh::EndpointAddr,
    preferred: Option<&'static [u8]>,
) -> anyhow::Result<iroh::endpoint::Connection> {
    if let Some(alpn) = preferred {
        return Ok(endpoint.connect(addr, alpn).await?);
    }
    let mut last_error = None;
    for alpn in [ALPN, METADATA_ALPN, IMAGE_ALPN, LEGACY_ALPN] {
        match endpoint.connect(addr.clone(), alpn).await {
            Ok(connection) => return Ok(connection),
            Err(error) => last_error = Some(error),
        }
    }
    Err(last_error
        .map(anyhow::Error::from)
        .unwrap_or_else(|| anyhow::anyhow!("errors.syncFailed")))
}

async fn dial_sync_with(
    endpoint: Endpoint,
    vault: PathBuf,
    peer: PeerConfig,
    app: Option<&AppHandle>,
    preferred: Option<&'static [u8]>,
) -> anyhow::Result<((usize, Option<bool>, bool), &'static [u8])> {
    let addr = peer.endpoint_addr()?;
    let connection = connect_sync(&endpoint, addr, preferred).await?;
    let negotiated = known_alpn(connection.alpn());
    let (mut send, mut recv) = connection.open_bi().await?;

    let images_supported = connection.alpn() != LEGACY_ALPN;
    let structural_supported = connection.alpn() == ALPN;
    let metadata_supported = structural_supported || connection.alpn() == METADATA_ALPN;
    let manager = app
        .map(|app| app.state::<AppState>().crdt.clone())
        .unwrap_or_default();
    let changed_structure = if structural_supported {
        let catalog = blocking(|| {
            crate::catalog_sync::prepare(&vault, &manager, &endpoint.id().to_string())
        })?;
        send_packet(&mut send, &Packet::Catalog(catalog)).await?;
        let Packet::Catalog(remote) = recv_packet(&mut recv).await? else {
            bail!("errors.unexpectedPacketSync");
        };
        let changed =
            crate::catalog_sync::merge(&vault, &manager, &remote, &endpoint.id().to_string())?;
        // Applying a deletion can create a review note. Share its identity
        // before its content appears in the manifest.
        send_packet(&mut send, &Packet::Catalog(crate::catalog::load(&vault)?)).await?;
        let Packet::Catalog(final_catalog) = recv_packet(&mut recv).await? else {
            bail!("errors.unexpectedPacketSync");
        };
        changed
            + crate::catalog_sync::merge(
                &vault,
                &manager,
                &final_catalog,
                &endpoint.id().to_string(),
            )?
    } else {
        0
    };
    let my_manifest =
        blocking(|| sync_manifest(&vault, images_supported, metadata_supported, &manager))?;
    send_packet(&mut send, &Packet::Manifest(my_manifest.clone())).await?;

    let mut changed = changed_structure;
    let mut conflict_created = false;
    loop {
        let packet: Packet = recv_packet(&mut recv).await?;
        match packet {
            Packet::Request { path } => {
                let meta = my_manifest.get(&path).context("errors.metaMissing")?;
                send_sync_content(
                    &mut send,
                    &vault,
                    meta,
                    metadata_supported,
                    structural_supported,
                )
                .await?;
            }
            packet @ (Packet::Put { .. }
            | Packet::ImagePut { .. }
            | Packet::JsonPut { .. }
            | Packet::IdentifiedPut { .. }) => {
                let (meta, content, entry_id) = unpack_identified_content(
                    packet,
                    images_supported,
                    metadata_supported,
                    structural_supported,
                )?;
                let outcome = if let Some(id) = entry_id {
                    write_identified_content(&vault, &id, &meta.path, &content, app)?
                } else {
                    write_sync_content(&vault, &meta.path, &content, app)?
                };
                if outcome.changed {
                    changed += 1;
                }
                conflict_created |= outcome.conflict_created;
            }
            Packet::Done => break,
            _ => bail!("errors.unexpectedPacketSync"),
        }
    }

    let direct = connection_is_direct(&connection);
    connection.close(0u32.into(), b"sync done");
    Ok(((changed, direct, conflict_created), negotiated))
}

async fn serve_sync(
    send: &mut iroh::endpoint::SendStream,
    recv: &mut iroh::endpoint::RecvStream,
    vault: &Path,
    remote_manifest: Manifest,
    app: Option<&AppHandle>,
    images_supported: bool,
    metadata_supported: bool,
) -> anyhow::Result<usize> {
    serve_sync_core(
        send,
        recv,
        vault,
        remote_manifest,
        app,
        images_supported,
        metadata_supported,
        false,
    )
    .await
}

async fn serve_catalog(
    send: &mut iroh::endpoint::SendStream,
    recv: &mut iroh::endpoint::RecvStream,
    vault: &Path,
    remote: &crate::catalog::Catalog,
    manager: &CrdtManager,
    device: &str,
) -> anyhow::Result<usize> {
    let changed = crate::catalog_sync::merge(vault, manager, remote, device)?;
    send_packet(send, &Packet::Catalog(crate::catalog::load(vault)?)).await?;
    let Packet::Catalog(final_catalog) = recv_packet(recv).await? else {
        bail!("errors.unexpectedPacketSync");
    };
    let final_changed = crate::catalog_sync::merge(vault, manager, &final_catalog, device)?;
    send_packet(send, &Packet::Catalog(crate::catalog::load(vault)?)).await?;
    Ok(changed + final_changed)
}

async fn serve_sync_core(
    send: &mut iroh::endpoint::SendStream,
    recv: &mut iroh::endpoint::RecvStream,
    vault: &Path,
    remote_manifest: Manifest,
    app: Option<&AppHandle>,
    images_supported: bool,
    metadata_supported: bool,
    structural_supported: bool,
) -> anyhow::Result<usize> {
    let manager = app
        .map(|app| app.state::<AppState>().crdt.clone())
        .unwrap_or_default();
    let local_manifest =
        blocking(|| sync_manifest(vault, images_supported, metadata_supported, &manager))?;
    if !images_supported
        && remote_manifest
            .keys()
            .any(|path| crate::local_images::is_sync_image(path))
    {
        bail!("errors.unexpectedPacketSync");
    }
    if !metadata_supported && remote_manifest.contains_key(crate::link_operations::RELATIVE_PATH) {
        bail!("errors.unexpectedPacketSync");
    }
    let mut changed = 0;

    // Send notes that remote doesn't have or remote has older
    for (path, local_meta) in &local_manifest {
        if skip_markdown_sync(path, &local_manifest, &remote_manifest) {
            continue;
        }
        let needs_send = match remote_manifest.get(path) {
            None => true,
            Some(remote_meta) if is_crdt_state(path) || crate::links::is_sync_metadata(path) => {
                local_meta.hash != remote_meta.hash
            }
            Some(remote_meta) => {
                local_meta.modified_ms > remote_meta.modified_ms
                    && local_meta.hash != remote_meta.hash
            }
        };

        if needs_send {
            send_sync_content(
                send,
                vault,
                local_meta,
                metadata_supported,
                structural_supported,
            )
            .await?;
        }
    }

    // Request notes that remote has newer
    for (path, remote_meta) in &remote_manifest {
        if skip_markdown_sync(path, &local_manifest, &remote_manifest) {
            continue;
        }
        let needs_request = match local_manifest.get(path) {
            None => true,
            Some(local_meta) if is_crdt_state(path) || crate::links::is_sync_metadata(path) => {
                remote_meta.hash != local_meta.hash
            }
            Some(local_meta) => {
                remote_meta.modified_ms > local_meta.modified_ms
                    && remote_meta.hash != local_meta.hash
            }
        };

        if needs_request {
            send_packet(send, &Packet::Request { path: path.clone() }).await?;
            let packet: Packet = recv_packet(recv).await?;
            let (meta, content, entry_id) = unpack_identified_content(
                packet,
                images_supported,
                metadata_supported,
                structural_supported,
            )?;
            if meta.path != *path {
                bail!("errors.unexpectedPacketSync");
            }
            let outcome = if let Some(id) = entry_id {
                write_identified_content(vault, &id, &meta.path, &content, app)?
            } else {
                write_sync_content(vault, &meta.path, &content, app)?
            };
            if outcome.changed {
                changed += 1;
            }
        }
    }

    send_packet(send, &Packet::Done).await?;
    // Flush gracefully: CONNECTION_CLOSE right after a write can drop the
    // buffered Done packet, aborting the dialer with "connection lost".
    send.finish()?;
    let _ = tokio::time::timeout(Duration::from_secs(2), send.stopped()).await;
    Ok(changed)
}

fn sync_manifest(
    root: &Path,
    images_supported: bool,
    metadata_supported: bool,
    manager: &CrdtManager,
) -> anyhow::Result<Manifest> {
    // Establish the same initial history at the sender before a legacy raw
    // receipt can establish it at the receiver. Import external Markdown edits
    // before comparing states; otherwise skipping Markdown can hide those edits.
    crate::structural::exclusive(root, manager, || {
        for item in vault::list_vault_items(root)?
            .into_iter()
            .filter(|item| !item.is_dir)
        {
            manager.ensure_synced_doc(root, &item.path)?;
        }
        Ok(())
    })?;
    let mut manifest = vault::build_manifest(root)?;
    if !images_supported {
        manifest.retain(|path, _| !crate::local_images::is_sync_image(path));
    }
    if !metadata_supported {
        manifest.remove(crate::link_operations::RELATIVE_PATH);
    }
    Ok(manifest)
}

async fn send_sync_content(
    send: &mut iroh::endpoint::SendStream,
    root: &Path,
    meta: &NoteMeta,
    metadata_supported: bool,
    structural_supported: bool,
) -> anyhow::Result<()> {
    let content = read_sync_content(root, &meta.path)?;
    // Applying another packet can change a CRDT while this round is running.
    // The integrity fields describe the bytes actually sent, not the earlier
    // manifest snapshot.
    let mut meta = meta.clone();
    meta.size = content.len() as u64;
    meta.hash = blake3::hash(&content).to_hex().to_string();
    let note_path = if is_crdt_state(&meta.path) {
        Some(CrdtManager::decode_file(&meta.path, &content)?.0)
    } else if vault::is_markdown(Path::new(&meta.path)) {
        Some(meta.path.clone())
    } else {
        None
    };
    let packet = if let Some(note_path) = note_path.filter(|_| structural_supported) {
        let catalog = crate::catalog::resolved(root)?;
        let entry = catalog
            .values()
            .find(|entry| !entry.deleted() && !entry.is_dir && entry.path == note_path)
            .context("note identity is unavailable")?;
        Packet::IdentifiedPut {
            entry_id: entry.id.clone(),
            meta: meta.clone(),
            content_base64: STANDARD.encode(content),
        }
    } else if metadata_supported && crate::links::is_sync_metadata(&meta.path) {
        Packet::JsonPut {
            meta: meta.clone(),
            content: serde_json::from_slice(&content)?,
        }
    } else if crate::local_images::is_sync_image(&meta.path) {
        Packet::ImagePut {
            meta: meta.clone(),
            content_base64: STANDARD.encode(content),
        }
    } else {
        Packet::Put {
            meta: meta.clone(),
            content,
        }
    };
    send_packet(send, &packet).await
}

fn unpack_identified_content(
    packet: Packet,
    images_supported: bool,
    metadata_supported: bool,
    structural_supported: bool,
) -> anyhow::Result<(NoteMeta, Vec<u8>, Option<String>)> {
    if let Packet::IdentifiedPut {
        entry_id,
        meta,
        content_base64,
    } = packet
    {
        if !structural_supported
            || entry_id.len() != 64
            || !entry_id.bytes().all(|byte| byte.is_ascii_hexdigit())
            || (!is_crdt_state(&meta.path) && !vault::is_markdown(Path::new(&meta.path)))
            || content_base64.len() > MAX_PACKET_BYTES
            || meta.size > (MAX_PACKET_BYTES / 4 * 3) as u64
        {
            bail!("invalid identified note packet");
        }
        let content = STANDARD.decode(content_base64)?;
        if content.len() as u64 != meta.size
            || blake3::hash(&content).to_hex().as_str() != meta.hash
        {
            bail!("invalid identified note hash");
        }
        Ok((meta, content, Some(entry_id)))
    } else {
        let (meta, bytes) = unpack_sync_content(packet, images_supported, metadata_supported)?;
        if structural_supported
            && (is_crdt_state(&meta.path) || vault::is_markdown(Path::new(&meta.path)))
        {
            bail!("note identity is required");
        }
        Ok((meta, bytes, None))
    }
}

fn write_identified_content(
    root: &Path,
    id: &str,
    path: &str,
    content: &[u8],
    app: Option<&AppHandle>,
) -> anyhow::Result<WriteOutcome> {
    let manager = app
        .map(|app| app.state::<AppState>().crdt.clone())
        .unwrap_or_default();
    crate::structural::exclusive(root, &manager, || {
        write_identified_inner(root, id, path, content, app)
    })
}

fn write_identified_inner(
    root: &Path,
    id: &str,
    path: &str,
    content: &[u8],
    app: Option<&AppHandle>,
) -> anyhow::Result<WriteOutcome> {
    let resolved = crate::catalog::resolved(root)?;
    let entry = resolved.get(id).context("unknown note identity")?;
    if entry.is_dir {
        bail!("note packet belongs to a directory");
    }
    let (original_path, state, text) = if is_crdt_state(path) {
        let (original, update) = CrdtManager::decode_file(path, content)?;
        let doc = yrs::Doc::new();
        doc.transact_mut()
            .apply_update(yrs::Update::decode_v1(update)?)?;
        let text = doc
            .get_or_insert_text("content")
            .get_string(&doc.transact());
        (original, Some(update), text)
    } else {
        (path.into(), None, std::str::from_utf8(content)?.into())
    };
    if !entry.aliases.contains(&original_path) {
        bail!("note packet path does not belong to identity");
    }
    if entry.deleted() {
        let copy = crate::catalog_sync::preserve_deleted(root, entry, &text, state)?;
        if let (Some(app), Some(copy)) = (app, copy.as_ref()) {
            let _ = app.emit(
                "p2p:conflict",
                NetworkEventPayload::Conflict {
                    note_path: original_path,
                    conflict_path: copy.clone(),
                },
            );
        }
        return Ok(WriteOutcome {
            changed: copy.is_some(),
            conflict_created: copy.is_some(),
        });
    }
    let destination = &entry.path;
    let outcome = if let Some(update) = state {
        let mut bytes = Vec::with_capacity(4 + destination.len() + update.len());
        bytes.extend_from_slice(&(destination.len() as u32).to_be_bytes());
        bytes.extend_from_slice(destination.as_bytes());
        bytes.extend_from_slice(update);
        write_native_content(
            root,
            &CrdtManager::state_relative_path(destination),
            &bytes,
            app,
        )?
    } else {
        write_native_content(root, destination, content, app)?
    };
    let manager = app
        .map(|app| app.state::<AppState>().crdt.clone())
        .unwrap_or_default();
    crate::structural::exclusive(root, &manager, || {
        let mut bindings = crate::structural::load_paths(root)?;
        bindings.paths.insert(id.into(), destination.clone());
        crate::structural::save_paths(root, &bindings)
    })?;
    Ok(outcome)
}

fn legacy_entry(root: &Path, path: &str) -> anyhow::Result<Option<crate::catalog::ResolvedEntry>> {
    if !crate::catalog::file_path(root).exists() {
        return Ok(None);
    }
    let entries = crate::catalog::resolved(root)?;
    let mut matching: Vec<_> = entries
        .values()
        .filter(|entry| !entry.is_dir && entry.aliases.contains(path))
        .cloned()
        .collect();
    // A legacy packet cannot distinguish a deleted identity from a fresh note
    // at the same name. Preserve it as a review copy instead of editing either.
    matching.sort_by_key(|entry| (!entry.deleted(), entry.id.clone()));
    Ok(matching.into_iter().next())
}

pub(crate) fn apply_identified_update(
    root: &Path,
    id: &str,
    original_path: &str,
    update: &[u8],
    manager: &CrdtManager,
    app: Option<&AppHandle>,
) -> anyhow::Result<bool> {
    crate::structural::exclusive(root, manager, || {
        let entries = crate::catalog::resolved(root)?;
        let entry = entries.get(id).context("unknown note identity")?;
        if entry.is_dir || !entry.aliases.contains(original_path) {
            bail!("invalid live note identity");
        }
        if entry.deleted() {
            let doc = yrs::Doc::new();
            if let Some(previous) = crate::catalog_sync::deleted_state(root, id)? {
                doc.transact_mut()
                    .apply_update(yrs::Update::decode_v1(&previous)?)?;
            }
            doc.transact_mut()
                .apply_update(yrs::Update::decode_v1(update)?)?;
            let text = doc
                .get_or_insert_text("content")
                .get_string(&doc.transact());
            let copy = crate::catalog_sync::preserve_deleted(
                root,
                entry,
                &text,
                Some(&CrdtManager::encode_state(&doc)),
            )?;
            if let (Some(app), Some(copy)) = (app, copy.as_ref()) {
                let _ = app.emit(
                    "p2p:conflict",
                    NetworkEventPayload::Conflict {
                        note_path: original_path.into(),
                        conflict_path: copy.clone(),
                    },
                );
            }
            return Ok(copy.is_some());
        }
        let merged = manager.apply_update(root, &entry.path, update)?;
        if merged.changed {
            if let Some(app) = app {
                let _ = app.emit(
                    "p2p:crdt-update",
                    NetworkEventPayload::RemoteCrdtUpdate {
                        note_path: entry.path.clone(),
                        update: merged.state,
                    },
                );
            }
        }
        Ok(merged.changed)
    })
}

fn unpack_sync_content(
    packet: Packet,
    images_supported: bool,
    metadata_supported: bool,
) -> anyhow::Result<(NoteMeta, Vec<u8>)> {
    match packet {
        Packet::JsonPut { meta, content }
            if metadata_supported && crate::links::is_sync_metadata(&meta.path) =>
        {
            let bytes = serde_json::to_vec_pretty(&content)?;
            if bytes.len() > crate::link_operations::MAX_BYTES {
                bail!("invalid link metadata size");
            }
            Ok((meta, bytes))
        }
        Packet::Put { meta, content }
            if !crate::local_images::is_sync_image(&meta.path)
                && (metadata_supported || meta.path != crate::link_operations::RELATIVE_PATH) =>
        {
            Ok((meta, content))
        }
        Packet::ImagePut {
            meta,
            content_base64,
        } if images_supported => {
            let name = crate::local_images::sync_name(&meta.path)?;
            let (id, _) = crate::local_images::image_name(name)?;
            if meta.hash != id
                || meta.size > crate::local_images::MAX_STORED_BYTES as u64
                || content_base64.len() > crate::local_images::MAX_STORED_BYTES.div_ceil(3) * 4
            {
                bail!("errors.localImageInvalid");
            }
            let content = STANDARD.decode(content_base64)?;
            if content.len() as u64 != meta.size {
                bail!("errors.localImageInvalid");
            }
            Ok((meta, content))
        }
        _ => bail!("errors.unexpectedPacketSync"),
    }
}

fn is_crdt_state(path: &str) -> bool {
    path.starts_with(".lownotes/crdt/") && path.ends_with(".bin")
}

fn skip_markdown_sync(path: &str, local: &Manifest, remote: &Manifest) -> bool {
    // Modern peers exchange the authority rather than importing its projection
    // as extra legacy additions. Older peers can still read the plain list.
    if path == crate::links::LINKS_REL_PATH
        && local.contains_key(crate::link_operations::RELATIVE_PATH)
        && remote.contains_key(crate::link_operations::RELATIVE_PATH)
    {
        return true;
    }
    if !vault::is_markdown(Path::new(path)) {
        return false;
    }
    let state_path = CrdtManager::state_relative_path(path);
    local.contains_key(&state_path) || remote.contains_key(&state_path)
}

fn read_sync_content(vault_path: &Path, path: &str) -> anyhow::Result<Vec<u8>> {
    if crate::links::is_sync_metadata(path) {
        Ok(std::fs::read(vault::safe_join(vault_path, path)?)?)
    } else if crate::local_images::is_sync_image(path) {
        Ok(crate::local_images::load(vault_path, crate::local_images::sync_name(path)?)?.bytes)
    } else if is_crdt_state(path) {
        Ok(std::fs::read(vault::safe_join(vault_path, path)?)?)
    } else {
        Ok(vault::read_note(vault_path, path)?.into_bytes())
    }
}

struct WriteOutcome {
    changed: bool,
    conflict_created: bool,
}

fn write_sync_content(
    vault_path: &Path,
    path: &str,
    content: &[u8],
    app: Option<&AppHandle>,
) -> anyhow::Result<WriteOutcome> {
    let manager = app
        .map(|app| app.state::<AppState>().crdt.clone())
        .unwrap_or_default();
    crate::structural::exclusive(vault_path, &manager, || {
        write_sync_inner(vault_path, path, content, app)
    })
}

fn write_sync_inner(
    vault_path: &Path,
    path: &str,
    content: &[u8],
    app: Option<&AppHandle>,
) -> anyhow::Result<WriteOutcome> {
    let legacy_path = if is_crdt_state(path) {
        Some(CrdtManager::decode_file(path, content)?.0)
    } else if vault::is_markdown(Path::new(path)) {
        Some(path.into())
    } else {
        None
    };
    if let Some(entry) = legacy_path
        .as_ref()
        .map(|path| legacy_entry(vault_path, path))
        .transpose()?
        .flatten()
    {
        if entry.deleted() || legacy_path.as_deref() != Some(&entry.path) {
            return write_identified_content(vault_path, &entry.id, path, content, app);
        }
    }
    write_native_content(vault_path, path, content, app)
}

fn write_native_content(
    vault_path: &Path,
    path: &str,
    content: &[u8],
    app: Option<&AppHandle>,
) -> anyhow::Result<WriteOutcome> {
    let manager = app
        .map(|app| app.state::<AppState>().crdt.clone())
        .unwrap_or_default();
    crate::structural::exclusive(vault_path, &manager, || {
        write_native_inner(vault_path, path, content, app)
    })
}

fn write_native_inner(
    vault_path: &Path,
    path: &str,
    content: &[u8],
    app: Option<&AppHandle>,
) -> anyhow::Result<WriteOutcome> {
    if crate::links::is_sync_metadata(path) {
        Ok(WriteOutcome {
            changed: crate::links::merge_sync(vault_path, path, content)?,
            conflict_created: false,
        })
    } else if crate::local_images::is_sync_image(path) {
        let changed = crate::local_images::insert(
            vault_path,
            crate::local_images::sync_name(path)?,
            content,
        )?;
        Ok(WriteOutcome {
            changed,
            conflict_created: false,
        })
    } else if is_crdt_state(path) {
        let manager = app
            .map(|app| app.state::<AppState>().crdt.clone())
            .unwrap_or_default();
        let (note_path, result) = manager.merge_state_file(vault_path, path, content)?;
        if let (Some(app), Some(conflict_path)) = (app, result.conflict_path.as_ref()) {
            let _ = app.emit(
                "p2p:conflict",
                NetworkEventPayload::Conflict {
                    note_path: note_path.clone(),
                    conflict_path: conflict_path.clone(),
                },
            );
        }
        if result.changed {
            if let Some(app) = app {
                let _ = app.emit(
                    "p2p:crdt-update",
                    NetworkEventPayload::RemoteCrdtUpdate {
                        note_path,
                        update: result.state,
                    },
                );
            }
        }
        Ok(WriteOutcome {
            changed: result.changed,
            conflict_created: result.conflict_path.is_some(),
        })
    } else {
        let manager = app
            .map(|app| app.state::<AppState>().crdt.clone())
            .unwrap_or_default();
        let result = manager.receive_note_text(vault_path, path, std::str::from_utf8(content)?)?;
        if result.changed {
            if let Some(app) = app {
                let _ = app.emit(
                    "p2p:crdt-update",
                    NetworkEventPayload::RemoteCrdtUpdate {
                        note_path: path.into(),
                        update: result.state,
                    },
                );
            }
        }
        Ok(WriteOutcome {
            changed: result.changed,
            conflict_created: false,
        })
    }
}

async fn send_crdt_to_peer(
    endpoint: Endpoint,
    live: LiveConnections,
    peer: PeerConfig,
    note_path: String,
    update: Vec<u8>,
    entry_id: Option<String>,
) -> anyhow::Result<()> {
    send_live(&endpoint, &live, &peer, |alpn| {
        Ok(if alpn == ALPN {
            Packet::IdentifiedCrdt {
                entry_id: entry_id
                    .clone()
                    .context("live note identity is unavailable")?,
                note_path: note_path.clone(),
                update_base64: STANDARD.encode(&update),
            }
        } else {
            Packet::CrdtUpdate {
                note_path: note_path.clone(),
                update: update.clone(),
            }
        })
    })
    .await
}

async fn send_awareness_to_peer(
    endpoint: Endpoint,
    live: LiveConnections,
    peer: PeerConfig,
    note_path: String,
    update: Vec<u8>,
) -> anyhow::Result<()> {
    send_live(&endpoint, &live, &peer, |_| {
        Ok(Packet::Awareness {
            note_path: note_path.clone(),
            update: update.clone(),
        })
    })
    .await
}

fn connection_is_direct(connection: &iroh::endpoint::Connection) -> Option<bool> {
    let paths = connection.paths();
    let selected = paths.iter().find(|path| path.is_selected())?;
    Some(selected.is_ip())
}

async fn send_packet(
    stream: &mut iroh::endpoint::SendStream,
    packet: &Packet,
) -> anyhow::Result<()> {
    let bytes = serde_json::to_vec(packet)?;
    if bytes.len() > MAX_PACKET_BYTES {
        bail!("errors.packetTooLarge");
    }
    stream
        .write_all(&(bytes.len() as u32).to_be_bytes())
        .await?;
    stream.write_all(&bytes).await?;
    Ok(())
}

async fn recv_packet<T: DeserializeOwned>(
    stream: &mut iroh::endpoint::RecvStream,
) -> anyhow::Result<T> {
    recv_packet_within(stream, MAX_PACKET_BYTES, PACKET_READ_TIMEOUT).await
}

/// Read one length-prefixed JSON packet, refusing it before allocating when it
/// is larger than `limit`, and giving up when the peer stalls.
async fn recv_packet_within<T: DeserializeOwned>(
    stream: &mut iroh::endpoint::RecvStream,
    limit: usize,
    timeout: Duration,
) -> anyhow::Result<T> {
    tokio::time::timeout(timeout, async {
        let mut len_buf = [0u8; 4];
        stream.read_exact(&mut len_buf).await?;
        let len = u32::from_be_bytes(len_buf) as usize;
        if len > limit {
            bail!("errors.packetReceivedTooLarge");
        }
        let mut buf = vec![0u8; len];
        stream.read_exact(&mut buf).await?;
        Ok(serde_json::from_slice(&buf)?)
    })
    .await
    .context("errors.packetTimeout")?
}

/// Compare pairing tokens without leaking the matching prefix through timing.
fn tokens_match(presented: &str, expected: &str) -> bool {
    // blake3::Hash equality is constant-time.
    !expected.is_empty() && blake3::hash(presented.as_bytes()) == blake3::hash(expected.as_bytes())
}

/// The requester as proven by the encrypted connection: its id is the
/// connection's remote id, its ticket must name the same endpoint, and the
/// display name is bounded.
fn authenticated_requester(
    remote_id: &iroh::EndpointId,
    requester: PeerConfig,
) -> Option<PeerConfig> {
    let ticket: EndpointTicket = requester.ticket.parse().ok()?;
    if ticket.endpoint_addr().id != *remote_id {
        return None;
    }
    let name: String = requester
        .name
        .trim()
        .chars()
        .filter(|c| !c.is_control())
        .take(MAX_DEVICE_NAME_CHARS)
        .collect();
    Some(PeerConfig {
        name: if name.is_empty() {
            remote_id.to_string().chars().take(10).collect()
        } else {
            name
        },
        endpoint_id: remote_id.to_string(),
        ticket: requester.ticket,
    })
}

/// Replace the vault's pairing token and persist it. Returns the new token, or
/// `None` (keeping the old token) when it cannot be saved.
pub(crate) fn rotate_pairing_token(
    settings: &Arc<RwLock<AppSettings>>,
    vault_id: &str,
) -> Option<String> {
    let mut s = settings.write();
    let vault = s.vaults.iter_mut().find(|v| v.id == vault_id)?;
    let previous = std::mem::replace(&mut vault.pairing_token, crate::config::new_pairing_token());
    let next = vault.pairing_token.clone();
    if let Err(error) = s.save() {
        tracing::error!("[p2p] could not persist a rotated pairing token: {error:#}");
        if let Some(vault) = s.vaults.iter_mut().find(|v| v.id == vault_id) {
            vault.pairing_token = previous;
        }
        return None;
    }
    Some(next)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;
    use yrs::{updates::decoder::Decode, ReadTxn, Text, Transact};

    #[test]
    fn legacy_markdown_receipt_keeps_existing_history_and_cannot_replay_old_text() {
        let root = tempfile::tempdir().unwrap();
        vault::save_note(root.path(), "note.md", "before").unwrap();
        let manager = CrdtManager::new();
        let before = manager.get_or_create_doc(root.path(), "note.md").unwrap();
        assert!(
            write_sync_content(root.path(), "note.md", "received 🙂".as_bytes(), None)
                .unwrap()
                .changed
        );
        let after = CrdtManager::new()
            .get_or_create_doc(root.path(), "note.md")
            .unwrap();
        let previous = yrs::Doc::new();
        previous
            .transact_mut()
            .apply_update(yrs::Update::decode_v1(&before).unwrap())
            .unwrap();
        let current = yrs::Doc::new();
        current
            .transact_mut()
            .apply_update(yrs::Update::decode_v1(&after).unwrap())
            .unwrap();
        for (client, clock) in previous.transact().state_vector().iter() {
            assert!(current.transact().state_vector().get(client) >= *clock);
        }
        current
            .transact_mut()
            .apply_update(yrs::Update::decode_v1(&before).unwrap())
            .unwrap();
        assert_eq!(
            current
                .get_or_insert_text("content")
                .get_string(&current.transact()),
            "received 🙂"
        );
        // Retained live caches also import the durable received edit.
        manager
            .apply_update(root.path(), "note.md", &after)
            .unwrap();
        assert_eq!(
            vault::read_note(root.path(), "note.md").unwrap(),
            "received 🙂"
        );
        assert!(
            !write_sync_content(root.path(), "note.md", "received 🙂".as_bytes(), None)
                .unwrap()
                .changed
        );
    }

    #[test]
    fn initial_legacy_receipt_keeps_import_genesis_and_validates_before_writing() {
        let received = tempfile::tempdir().unwrap();
        let imported = tempfile::tempdir().unwrap();
        assert!(
            write_sync_content(received.path(), "folder/note.md", b"same seed", None)
                .unwrap()
                .changed
        );
        vault::save_note(imported.path(), "folder/note.md", "same seed").unwrap();
        let received_state = CrdtManager::new()
            .get_or_create_doc(received.path(), "folder/note.md")
            .unwrap();
        let imported_state = CrdtManager::new()
            .get_or_create_doc(imported.path(), "folder/note.md")
            .unwrap();
        assert_eq!(received_state, imported_state);
        let original = fs::read(received.path().join("folder/note.md")).unwrap();
        let state_path = received
            .path()
            .join(CrdtManager::state_relative_path("folder/note.md"));
        let state_file = fs::read(&state_path).unwrap();
        assert!(write_sync_content(received.path(), "folder/note.md", &[0xff], None).is_err());
        assert!(write_sync_content(
            received.path(),
            "folder/note.md",
            &vec![b'a'; vault::MAX_NOTE_BYTES as usize + 1],
            None
        )
        .is_err());
        assert!(
            write_sync_content(received.path(), "settings.json", b"unknown packet", None).is_err()
        );
        assert!(write_sync_content(received.path(), "../outside.md", b"escape", None).is_err());
        assert_eq!(
            fs::read(received.path().join("folder/note.md")).unwrap(),
            original
        );
        assert_eq!(fs::read(state_path).unwrap(), state_file);
        assert!(!received.path().join("settings.json").exists());
    }

    fn temp_vault(tag: &str) -> PathBuf {
        let dir =
            std::env::temp_dir().join(format!("lownotes-sync-test-{}-{tag}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    fn peer_of(endpoint: &Endpoint, name: &str) -> PeerConfig {
        // These are real encrypted Iroh connections, with explicit local
        // addresses so CI does not depend on public relay/discovery services.
        let mut socket = endpoint
            .bound_sockets()
            .into_iter()
            .find(|socket| socket.is_ipv4())
            .unwrap();
        if socket.ip().is_unspecified() {
            socket.set_ip(std::net::Ipv4Addr::LOCALHOST.into());
        }
        PeerConfig {
            name: name.to_string(),
            endpoint_id: endpoint.id().to_string(),
            ticket: EndpointTicket::new(
                iroh::EndpointAddr::new(endpoint.id()).with_ip_addr(socket),
            )
            .to_string(),
        }
    }

    async fn bind_endpoint() -> Endpoint {
        Endpoint::builder(presets::Minimal)
            .clear_ip_transports()
            .bind_addr("127.0.0.1:0")
            .unwrap()
            .secret_key(SecretKey::generate())
            .alpns(vec![ALPN.to_vec()])
            .bind()
            .await
            .unwrap()
    }

    #[test]
    fn offline_peers_back_off_and_report_once() {
        let tracker = SyncTracker::default();
        let start = std::time::Instant::now();
        assert!(tracker.begin("peer"));
        assert!(
            !tracker.begin("peer"),
            "a second sync for the same peer must wait"
        );
        assert!(tracker.failed("peer", start), "first failure is reported");
        assert!(!tracker.due("peer", start + Duration::from_secs(30)));
        assert!(tracker.due("peer", start + Duration::from_secs(61)));
        let mut now = start;
        let mut delays = Vec::new();
        for _ in 0..6 {
            assert!(tracker.begin("peer"));
            assert!(!tracker.failed("peer", now), "repeated failures stay quiet");
            let mut wait = 0;
            while !tracker.due("peer", now + Duration::from_secs(wait)) {
                wait += 30;
            }
            delays.push(wait);
            now += Duration::from_secs(wait);
        }
        assert_eq!(delays, [120, 240, 480, 900, 900, 900]);
        tracker.reset("peer");
        assert!(tracker.due("peer", now));
        assert!(tracker.begin("peer"));
        tracker.succeeded("peer", METADATA_ALPN, 2, now);
        assert_eq!(tracker.preferred_alpn("peer"), Some(METADATA_ALPN));
        assert!(
            tracker.due("peer", now),
            "a sync that changed something keeps the one-minute pass"
        );
        // A peer that keeps failing with its remembered version gets the full ladder again.
        for _ in 0..REMEMBERED_ALPN_ATTEMPTS {
            tracker.begin("peer");
            tracker.failed("peer", now);
        }
        assert_eq!(tracker.preferred_alpn("peer"), None);
    }

    #[test]
    fn quiet_peers_are_synced_less_often_until_something_happens() {
        let tracker = SyncTracker::default();
        let mut now = std::time::Instant::now();
        let mut gaps = Vec::new();
        for _ in 0..6 {
            assert!(tracker.begin("peer"));
            tracker.succeeded("peer", ALPN, 0, now);
            let mut wait = 0;
            while !tracker.due("peer", now + Duration::from_secs(wait)) {
                wait += 30;
            }
            gaps.push(wait);
            now += Duration::from_secs(wait);
        }
        assert_eq!(gaps, [60, 120, 240, 480, 600, 600]);
        // A local edit brings every healthy peer back to the one-minute pass.
        tracker.wake_all();
        assert!(tracker.due("peer", now));
        tracker.begin("peer");
        tracker.succeeded("peer", ALPN, 0, now);
        assert!(!tracker.due("peer", now));
        // So does a connection from the peer or "Sync now".
        tracker.reset("peer");
        assert!(tracker.due("peer", now));
    }

    #[test]
    fn queued_live_updates_keep_only_the_newest_per_note() {
        let crdt = |path: &str, byte: u8| NetworkCommand::BroadcastCrdt {
            note_path: path.into(),
            update: vec![byte],
        };
        let awareness = |path: &str, byte: u8| NetworkCommand::BroadcastAwareness {
            note_path: path.into(),
            update: vec![byte],
        };
        let batch = vec![
            crdt("a.md", 1),
            awareness("a.md", 1),
            NetworkCommand::SyncNow,
            crdt("b.md", 1),
            crdt("a.md", 2),
            awareness("a.md", 2),
            crdt("a.md", 3),
        ];
        let kept: Vec<String> = coalesce_live(batch)
            .into_iter()
            .map(|command| match command {
                NetworkCommand::BroadcastCrdt { note_path, update } => {
                    format!("crdt {note_path} {}", update[0])
                }
                NetworkCommand::BroadcastAwareness { note_path, update } => {
                    format!("awareness {note_path} {}", update[0])
                }
                NetworkCommand::SyncNow => "sync".into(),
                _ => "other".into(),
            })
            .collect();
        assert_eq!(
            kept,
            ["sync", "crdt b.md 1", "awareness a.md 2", "crdt a.md 3"]
        );
    }

    /// A stand-in peer that reads live packets: `reuse` keeps reading streams
    /// on one connection (current behavior), otherwise it closes after one.
    async fn live_listener(
        endpoint: Endpoint,
        reuse: bool,
    ) -> (
        Arc<parking_lot::Mutex<(usize, usize)>>,
        tokio::task::JoinHandle<()>,
    ) {
        let counts = Arc::new(parking_lot::Mutex::new((0usize, 0usize)));
        let seen = counts.clone();
        let task = tokio::spawn(async move {
            while let Some(incoming) = endpoint.accept().await {
                let connection = incoming.await.unwrap();
                seen.lock().0 += 1;
                let seen = seen.clone();
                tokio::spawn(async move {
                    while let Ok((_send, mut recv)) = connection.accept_bi().await {
                        if recv_packet::<Packet>(&mut recv).await.is_ok() {
                            seen.lock().1 += 1;
                        }
                        if !reuse {
                            connection.close(0u32.into(), b"done");
                            break;
                        }
                    }
                });
            }
        });
        (counts, task)
    }

    #[tokio::test]
    async fn live_messages_reuse_one_connection_and_fall_back_for_older_peers() {
        for reuse in [true, false] {
            let server = bind_endpoint().await;
            let client = bind_endpoint().await;
            let peer = peer_of(&server, "server");
            let (counts, task) = live_listener(server.clone(), reuse).await;
            let live = LiveConnections::default();
            for n in 0..3u8 {
                send_awareness_to_peer(
                    client.clone(),
                    live.clone(),
                    peer.clone(),
                    "a.md".into(),
                    vec![n],
                )
                .await
                .unwrap();
            }
            tokio::time::timeout(Duration::from_secs(10), async {
                while counts.lock().1 < 3 {
                    tokio::time::sleep(Duration::from_millis(20)).await;
                }
            })
            .await
            .expect("all live messages arrive");
            let (connections, packets) = *counts.lock();
            assert_eq!(packets, 3);
            if reuse {
                assert_eq!(connections, 1, "one connection for every live message");
            } else {
                assert!(connections >= 2, "an older peer still gets every message");
            }
            task.abort();
        }
    }

    #[test]
    fn pairing_tokens_compare_exactly_and_reject_empty_expectations() {
        assert!(tokens_match("abc", "abc"));
        assert!(!tokens_match("abd", "abc"));
        assert!(!tokens_match("", ""));
        assert!(!tokens_match("abc", ""));
    }

    #[tokio::test]
    async fn pairing_requester_is_bound_to_the_connection_identity() {
        let ep_a = bind_endpoint().await;
        let ep_b = bind_endpoint().await;
        let honest = peer_of(&ep_b, "  Laptop\u{7}  ");
        let checked = authenticated_requester(&ep_b.id(), honest.clone()).unwrap();
        assert_eq!(checked.endpoint_id, ep_b.id().to_string());
        assert_eq!(checked.name, "Laptop");

        // B presents A's ticket and id inside its packet: rejected.
        let forged = PeerConfig {
            name: "Forged".into(),
            ..peer_of(&ep_a, "A")
        };
        assert!(authenticated_requester(&ep_b.id(), forged).is_none());
        // A mismatched id with B's own ticket is rewritten to the proven id.
        let renamed = PeerConfig {
            endpoint_id: ep_a.id().to_string(),
            ..honest
        };
        assert_eq!(
            authenticated_requester(&ep_b.id(), renamed)
                .unwrap()
                .endpoint_id,
            ep_b.id().to_string()
        );
        let long = PeerConfig {
            name: "x".repeat(500),
            ..peer_of(&ep_b, "B")
        };
        assert_eq!(
            authenticated_requester(&ep_b.id(), long)
                .unwrap()
                .name
                .chars()
                .count(),
            MAX_DEVICE_NAME_CHARS
        );
    }

    #[tokio::test]
    async fn oversized_unauthenticated_packets_are_refused_before_allocation() {
        let ep_a = bind_endpoint().await;
        let ep_b = bind_endpoint().await;
        let addr: iroh::EndpointAddr = peer_of(&ep_a, "A").endpoint_addr().unwrap();
        let server = tokio::spawn({
            let ep_a = ep_a.clone();
            async move {
                let connection = ep_accept(&ep_a).await.await.unwrap();
                let (_send, mut recv) = connection.accept_bi().await.unwrap();
                recv_packet_within::<Packet>(
                    &mut recv,
                    MAX_UNAUTHENTICATED_PACKET_BYTES,
                    FIRST_PACKET_TIMEOUT,
                )
                .await
            }
        });
        let connection = ep_b.connect(addr, ALPN).await.unwrap();
        let (mut send, _recv) = connection.open_bi().await.unwrap();
        // Announce 1 MiB but send only the prefix: the server must refuse on the length.
        send.write_all(&(1024u32 * 1024).to_be_bytes())
            .await
            .unwrap();
        let error = server.await.unwrap().unwrap_err();
        assert!(
            error.to_string().contains("packetReceivedTooLarge"),
            "{error:#}"
        );
    }

    #[tokio::test]
    async fn stalled_packets_time_out() {
        let ep_a = bind_endpoint().await;
        let ep_b = bind_endpoint().await;
        let addr: iroh::EndpointAddr = peer_of(&ep_a, "A").endpoint_addr().unwrap();
        let server = tokio::spawn({
            let ep_a = ep_a.clone();
            async move {
                let connection = ep_accept(&ep_a).await.await.unwrap();
                let (_send, mut recv) = connection.accept_bi().await.unwrap();
                recv_packet_within::<Packet>(
                    &mut recv,
                    MAX_UNAUTHENTICATED_PACKET_BYTES,
                    Duration::from_millis(300),
                )
                .await
            }
        });
        let connection = ep_b.connect(addr, ALPN).await.unwrap();
        let (mut send, _recv) = connection.open_bi().await.unwrap();
        send.write_all(&64u32.to_be_bytes()).await.unwrap();
        send.write_all(b"{").await.unwrap();
        let error = server.await.unwrap().unwrap_err();
        assert!(error.to_string().contains("packetTimeout"), "{error:#}");
        drop(send);
    }

    #[tokio::test]
    async fn test_sync_exchanges_notes_between_vaults() {
        let vault_a = temp_vault("a");
        let vault_b = temp_vault("b");
        fs::write(vault_a.join("nota_a.md"), "# Nota A\n\nConteudo de A.").unwrap();
        fs::write(vault_b.join("nota_b.md"), "# Nota B\n\nConteudo de B.").unwrap();
        fs::create_dir_all(vault_a.join(".lownotes")).unwrap();
        fs::write(
            vault_a.join(".lownotes/links.json"),
            r#"{"version":1,"links":[{"source":"nota_a.md","target":"nota_b.md","origin":"manual"}]}"#,
        )
        .unwrap();

        let ep_a = bind_endpoint().await;
        let ep_b = bind_endpoint().await;
        let peer_a = peer_of(&ep_a, "Vault Casa");
        let peer_b = peer_of(&ep_b, "Notas Trabalho");

        let (accept_ep, accept_vault) = (ep_a.clone(), vault_a.clone());
        let responder = tokio::spawn(async move {
            for _ in 0..4 {
                let incoming = ep_accept(&accept_ep).await;
                let connection = incoming.await.unwrap();
                let (mut send, mut recv) = connection.accept_bi().await.unwrap();
                let mut packet: Packet = recv_packet(&mut recv).await.unwrap();
                if let Packet::Catalog(remote) = packet {
                    serve_catalog(
                        &mut send,
                        &mut recv,
                        &accept_vault,
                        &remote,
                        &CrdtManager::new(),
                        &accept_ep.id().to_string(),
                    )
                    .await
                    .unwrap();
                    packet = recv_packet(&mut recv).await.unwrap();
                }
                match packet {
                    Packet::Manifest(remote_manifest) => {
                        serve_sync_core(
                            &mut send,
                            &mut recv,
                            &accept_vault,
                            remote_manifest,
                            None,
                            true,
                            true,
                            true,
                        )
                        .await
                        .unwrap();
                    }
                    other => panic!("pacote inesperado: {other:?}"),
                }
                connection.close(0u32.into(), b"sync complete");
            }
        });

        let (changed_b, _direct, _) =
            dial_sync(ep_b.clone(), vault_b.clone(), peer_a.clone(), None)
                .await
                .unwrap();
        assert_eq!(
            changed_b, 2,
            "B recebe uma nota e a relação; a projeção repetida não é uma nova alteração"
        );
        assert!(
            vault_b.join("nota_a.md").exists(),
            "vault B nao recebeu nota_a.md"
        );
        assert_eq!(
            fs::read_to_string(vault_b.join("nota_a.md")).unwrap(),
            "# Nota A\n\nConteudo de A."
        );
        assert!(
            vault_a.join("nota_b.md").exists(),
            "vault A nao recebeu nota_b.md"
        );
        assert_eq!(
            fs::read_to_string(vault_a.join("nota_b.md")).unwrap(),
            "# Nota B\n\nConteudo de B."
        );
        // Hidden link store must travel with the sync (backup/restore guarantee)
        assert!(
            vault_b.join(".lownotes/links.json").exists(),
            "vault B nao recebeu .lownotes/links.json"
        );

        // Incremental: edit on B, second sync must converge A without ping-pong
        // Make the newer timestamp explicit: Windows can give two rapid writes
        // the same millisecond, which is a different reconciliation scenario.
        let previous_time = fs::metadata(vault_a.join("nota_b.md"))
            .unwrap()
            .modified()
            .unwrap();
        fs::write(
            vault_b.join("nota_b.md"),
            "# Nota B\n\nConteudo de B atualizado.",
        )
        .unwrap();
        filetime::set_file_mtime(
            vault_b.join("nota_b.md"),
            filetime::FileTime::from_system_time(previous_time + Duration::from_secs(1)),
        )
        .unwrap();
        let (changed_b2, _, _) = dial_sync(ep_b.clone(), vault_b.clone(), peer_a.clone(), None)
            .await
            .unwrap();
        assert_eq!(changed_b2, 0, "B nao deveria receber nada de volta");
        assert_eq!(
            fs::read_to_string(vault_a.join("nota_b.md")).unwrap(),
            "# Nota B\n\nConteudo de B atualizado."
        );
        assert_eq!(
            fs::read_to_string(vault_b.join("nota_a.md")).unwrap(),
            "# Nota A\n\nConteudo de A."
        );

        // Offline edits to the same note keep both complete versions rather
        // than interleaving their text into one line.
        let crdt_a = CrdtManager::new();
        let crdt_b = CrdtManager::new();
        let baseline_a = crdt_a.get_or_create_doc(&vault_a, "nota_b.md").unwrap();
        let baseline_b = crdt_b.get_or_create_doc(&vault_b, "nota_b.md").unwrap();
        assert_eq!(baseline_a, baseline_b);
        let editor_a = yrs::Doc::with_client_id(3001);
        editor_a
            .transact_mut()
            .apply_update(yrs::Update::decode_v1(&baseline_a).unwrap())
            .unwrap();
        editor_a
            .get_or_insert_text("content")
            .push(&mut editor_a.transact_mut(), " Alice");
        let editor_b = yrs::Doc::with_client_id(3002);
        editor_b
            .transact_mut()
            .apply_update(yrs::Update::decode_v1(&baseline_b).unwrap())
            .unwrap();
        editor_b
            .get_or_insert_text("content")
            .push(&mut editor_b.transact_mut(), " Bob");
        crdt_a
            .apply_update(&vault_a, "nota_b.md", &CrdtManager::encode_state(&editor_a))
            .unwrap();
        crdt_b
            .apply_update(&vault_b, "nota_b.md", &CrdtManager::encode_state(&editor_b))
            .unwrap();
        let (merged, _, conflict_created) =
            dial_sync(ep_b.clone(), vault_b.clone(), peer_a.clone(), None)
                .await
                .unwrap();
        assert_eq!(merged, 1);
        assert!(conflict_created);
        let text_a = fs::read_to_string(vault_a.join("nota_b.md")).unwrap();
        let text_b = fs::read_to_string(vault_b.join("nota_b.md")).unwrap();
        assert_eq!(text_a, text_b);
        assert!(text_a.ends_with(" Alice") || text_a.ends_with(" Bob"));
        assert!(!text_a.contains(" Alice Bob") && !text_a.contains(" Bob Alice"));
        let conflict_notes: Vec<_> = vault::list_vault_items(&vault_b)
            .unwrap()
            .into_iter()
            .filter(|item| item.path.contains("(conflict "))
            .collect();
        assert_eq!(conflict_notes.len(), 1);
        let other = vault::read_note(&vault_b, &conflict_notes[0].path).unwrap();
        assert_ne!(text_b, other);
        assert!(other.ends_with(" Alice") || other.ends_with(" Bob"));
        let (_, _, second_conflict) =
            dial_sync(ep_b.clone(), vault_b.clone(), peer_a.clone(), None)
                .await
                .unwrap();
        assert!(!second_conflict);
        responder.await.unwrap();
        assert_eq!(
            vault::read_note(&vault_a, &conflict_notes[0].path).unwrap(),
            other
        );

        let _ = peer_b;
        let _ = fs::remove_dir_all(&vault_a);
        let _ = fs::remove_dir_all(&vault_b);
    }

    #[tokio::test]
    async fn images_created_offline_on_both_devices_sync_incrementally_without_database_conflicts()
    {
        use image::ImageEncoder;
        let a = tempfile::tempdir().unwrap();
        let b = tempfile::tempdir().unwrap();
        let make_png = |color| {
            let image = image::RgbaImage::from_pixel(16, 16, image::Rgba(color));
            let mut bytes = Vec::new();
            image::codecs::png::PngEncoder::new(&mut bytes)
                .write_image(&image, 16, 16, image::ExtendedColorType::Rgba8)
                .unwrap();
            bytes
        };
        let link_a =
            crate::local_images::save_pasted(a.path(), make_png([255, 0, 0, 255])).unwrap();
        let link_b =
            crate::local_images::save_pasted(b.path(), make_png([0, 255, 0, 128])).unwrap();
        fs::write(a.path().join("a.md"), format!("![red]({link_a})")).unwrap();
        fs::write(b.path().join("b.md"), format!("![green]({link_b})")).unwrap();
        let ep_a = bind_endpoint().await;
        let ep_b = bind_endpoint().await;
        let peer_a = peer_of(&ep_a, "A");
        let server_ep = ep_a.clone();
        let server_root = a.path().to_path_buf();
        let responder = tokio::spawn(async move {
            for _ in 0..2 {
                let connection = ep_accept(&server_ep).await.await.unwrap();
                let (mut send, mut recv) = connection.accept_bi().await.unwrap();
                let Packet::Catalog(remote) = recv_packet(&mut recv).await.unwrap() else {
                    panic!("Expected catalog");
                };
                serve_catalog(
                    &mut send,
                    &mut recv,
                    &server_root,
                    &remote,
                    &CrdtManager::new(),
                    &server_ep.id().to_string(),
                )
                .await
                .unwrap();
                let Packet::Manifest(manifest) = recv_packet(&mut recv).await.unwrap() else {
                    panic!("Expected manifest");
                };
                serve_sync_core(
                    &mut send,
                    &mut recv,
                    &server_root,
                    manifest,
                    None,
                    true,
                    true,
                    true,
                )
                .await
                .unwrap();
            }
        });
        let (changed, _, _) = dial_sync(ep_b.clone(), b.path().to_path_buf(), peer_a.clone(), None)
            .await
            .unwrap();
        assert_eq!(changed, 2, "one new note and one new image");
        assert_eq!(crate::local_images::manifest(a.path()).unwrap().len(), 2);
        assert_eq!(crate::local_images::manifest(b.path()).unwrap().len(), 2);
        for link in [&link_a, &link_b] {
            let name = crate::local_images::link_name(link).unwrap();
            assert_eq!(
                crate::local_images::load(a.path(), name).unwrap().bytes,
                crate::local_images::load(b.path(), name).unwrap().bytes
            );
        }
        assert_eq!(
            dial_sync(ep_b.clone(), b.path().to_path_buf(), peer_a, None)
                .await
                .unwrap()
                .0,
            0
        );
        responder.await.unwrap();
        ep_a.close().await;
        ep_b.close().await;
    }

    #[tokio::test]
    async fn legacy_sync_still_exchanges_notes_without_sending_image_packets() {
        let a = tempfile::tempdir().unwrap();
        let b = tempfile::tempdir().unwrap();
        fs::write(a.path().join("a.md"), "old-compatible note").unwrap();
        let bytes = STANDARD.decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4//8/AAX+Av4N70a4AAAAAElFTkSuQmCC").unwrap();
        crate::local_images::save_pasted(a.path(), bytes).unwrap();
        let ep_a = Endpoint::builder(presets::N0)
            .secret_key(SecretKey::generate())
            .alpns(vec![LEGACY_ALPN.to_vec()])
            .bind()
            .await
            .unwrap();
        let ep_b = bind_endpoint().await;
        let peer_a = peer_of(&ep_a, "Old device");
        let root = a.path().to_path_buf();
        let server_ep = ep_a.clone();
        let responder = tokio::spawn(async move {
            // Ignore incompatible v4/v3 handshakes, then accept the v2 fallback.
            loop {
                let incoming = ep_accept(&server_ep).await;
                let Ok(connection) = incoming.await else {
                    continue;
                };
                let (mut send, mut recv) = connection.accept_bi().await.unwrap();
                let Packet::Manifest(manifest) = recv_packet(&mut recv).await.unwrap() else {
                    panic!("Expected manifest");
                };
                assert!(!manifest
                    .keys()
                    .any(|p| crate::local_images::is_sync_image(p)));
                serve_sync(&mut send, &mut recv, &root, manifest, None, false, false)
                    .await
                    .unwrap();
                break;
            }
        });
        let result = tokio::time::timeout(
            Duration::from_secs(30),
            dial_sync(ep_b.clone(), b.path().to_path_buf(), peer_a, None),
        )
        .await
        .unwrap()
        .unwrap();
        assert_eq!(result.0, 1);
        assert_eq!(
            fs::read_to_string(b.path().join("a.md")).unwrap(),
            "old-compatible note"
        );
        assert!(crate::local_images::manifest(b.path()).unwrap().is_empty());
        responder.await.unwrap();
        ep_a.close().await;
        ep_b.close().await;
    }

    #[test]
    fn binary_image_packets_fit_the_limit_and_reject_inconsistent_metadata() {
        let content = vec![255; crate::local_images::MAX_STORED_BYTES];
        let id = blake3::hash(&content).to_hex().to_string();
        let meta = NoteMeta {
            path: format!(".lownotes/images/{id}.png"),
            hash: id,
            size: content.len() as u64,
            modified_ms: 0,
        };
        let packet = Packet::ImagePut {
            meta: meta.clone(),
            content_base64: STANDARD.encode(&content),
        };
        assert!(serde_json::to_vec(&packet).unwrap().len() < MAX_PACKET_BYTES);
        assert!(unpack_sync_content(packet, false, false).is_err());
        let packet = Packet::ImagePut {
            meta,
            content_base64: STANDARD.encode(b"different data"),
        };
        assert!(unpack_sync_content(packet, true, true).is_err());
    }

    #[test]
    fn json_metadata_avoids_numeric_byte_expansion_and_is_rejected_on_older_protocols() {
        let mut history = crate::link_operations::LinkChanges::default();
        for index in 0..1800 {
            history.additions.insert(
                format!("add-{index:032x}"),
                crate::links::LinkEdge {
                    source: format!("{}-{index}.md", "a".repeat(4000)),
                    target: format!("{}.md", "b".repeat(4000)),
                    origin: crate::links::LinkOrigin::manual,
                },
            );
        }
        let bytes = history.encode().unwrap();
        assert!(bytes.len() > 10 * 1024 * 1024);
        let meta = NoteMeta {
            path: crate::link_operations::RELATIVE_PATH.into(),
            hash: blake3::hash(&bytes).to_hex().to_string(),
            size: bytes.len() as u64,
            modified_ms: 0,
        };
        let packet = Packet::JsonPut {
            meta: meta.clone(),
            content: serde_json::from_slice(&bytes).unwrap(),
        };
        assert!(serde_json::to_vec(&packet).unwrap().len() < MAX_PACKET_BYTES);
        let (_, received) = unpack_sync_content(packet, true, true).unwrap();
        assert_eq!(
            crate::link_operations::LinkChanges::decode(&received).unwrap(),
            history
        );
        let packet = Packet::JsonPut {
            meta,
            content: serde_json::from_slice(&bytes).unwrap(),
        };
        assert!(unpack_sync_content(packet, true, false).is_err());
    }

    #[tokio::test]
    async fn v3_fallback_keeps_images_and_legacy_links_without_sending_operation_packets() {
        let a = tempfile::tempdir().unwrap();
        let b = tempfile::tempdir().unwrap();
        fs::write(a.path().join("a.md"), "A").unwrap();
        fs::write(a.path().join("b.md"), "B").unwrap();
        crate::links::apply_operations(
            a.path(),
            &[crate::links::LinkOperation {
                source: "a.md".into(),
                target: "b.md".into(),
                action: crate::links::LinkAction::add,
            }],
            crate::links::LinkOrigin::manual,
        )
        .unwrap();
        let image = STANDARD.decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4//8/AAX+Av4N70a4AAAAAElFTkSuQmCC").unwrap();
        let link = crate::local_images::save_pasted(a.path(), image).unwrap();
        let server = Endpoint::builder(presets::N0)
            .secret_key(SecretKey::generate())
            .alpns(vec![IMAGE_ALPN.to_vec()])
            .bind()
            .await
            .unwrap();
        let client = bind_endpoint().await;
        let peer = peer_of(&server, "v3 peer");
        let accept_ep = server.clone();
        let root = a.path().to_path_buf();
        let responder = tokio::spawn(async move {
            loop {
                let Ok(connection) = ep_accept(&accept_ep).await.await else {
                    continue;
                };
                let (mut send, mut recv) = connection.accept_bi().await.unwrap();
                let Packet::Manifest(manifest) = recv_packet(&mut recv).await.unwrap() else {
                    panic!("Expected manifest");
                };
                assert!(!manifest.contains_key(crate::link_operations::RELATIVE_PATH));
                serve_sync(&mut send, &mut recv, &root, manifest, None, true, false)
                    .await
                    .unwrap();
                break;
            }
        });
        tokio::time::timeout(
            Duration::from_secs(30),
            dial_sync(client.clone(), b.path().into(), peer, None),
        )
        .await
        .unwrap()
        .unwrap();
        responder.await.unwrap();
        assert_eq!(crate::links::graph_links(b.path()).unwrap().len(), 1);
        let name = crate::local_images::link_name(&link).unwrap();
        assert_eq!(
            crate::local_images::load(a.path(), name).unwrap().bytes,
            crate::local_images::load(b.path(), name).unwrap().bytes
        );
        server.close().await;
        client.close().await;
    }

    async fn sync_test_pair(
        client: &Endpoint,
        client_root: &Path,
        server: &Endpoint,
        server_root: &Path,
    ) -> usize {
        let server_ep = server.clone();
        let root = server_root.to_path_buf();
        let peer = peer_of(server, "test replica");
        let responder = tokio::spawn(async move {
            let connection = ep_accept(&server_ep).await.await.unwrap();
            let (mut send, mut recv) = connection.accept_bi().await.unwrap();
            let Packet::Catalog(remote) = recv_packet(&mut recv).await.unwrap() else {
                panic!("Expected catalog");
            };
            serve_catalog(
                &mut send,
                &mut recv,
                &root,
                &remote,
                &CrdtManager::new(),
                &server_ep.id().to_string(),
            )
            .await
            .unwrap();
            let Packet::Manifest(manifest) = recv_packet(&mut recv).await.unwrap() else {
                panic!("Expected manifest");
            };
            serve_sync_core(
                &mut send, &mut recv, &root, manifest, None, true, true, true,
            )
            .await
            .unwrap();
        });
        let outcome = tokio::time::timeout(
            Duration::from_secs(30),
            dial_sync(client.clone(), client_root.to_path_buf(), peer, None),
        )
        .await
        .unwrap()
        .unwrap();
        responder.await.unwrap();
        outcome.0
    }

    #[tokio::test]
    async fn three_devices_merge_offline_map_changes_without_replaying_a_deleted_link() {
        use crate::links::{self, LinkAction, LinkOperation, LinkOrigin};
        let roots = [
            tempfile::tempdir().unwrap(),
            tempfile::tempdir().unwrap(),
            tempfile::tempdir().unwrap(),
        ];
        for root in &roots {
            for name in ["a.md", "b.md", "c.md", "d.md"] {
                fs::write(root.path().join(name), format!("# {name}\n")).unwrap();
            }
        }
        let endpoints = [
            bind_endpoint().await,
            bind_endpoint().await,
            bind_endpoint().await,
        ];
        let op = |target: &str, action| LinkOperation {
            source: "a.md".into(),
            target: target.into(),
            action,
        };
        links::apply_operations(
            roots[0].path(),
            &[op("b.md", LinkAction::add)],
            LinkOrigin::manual,
        )
        .unwrap();
        sync_test_pair(
            &endpoints[1],
            roots[1].path(),
            &endpoints[0],
            roots[0].path(),
        )
        .await;
        sync_test_pair(
            &endpoints[2],
            roots[2].path(),
            &endpoints[0],
            roots[0].path(),
        )
        .await;
        let stale_operations =
            fs::read(roots[0].path().join(crate::link_operations::RELATIVE_PATH)).unwrap();
        let stale_projection = fs::read(roots[0].path().join(links::LINKS_REL_PATH)).unwrap();
        // Separate offline operations, deliberately unrelated file timestamps.
        links::apply_operations(
            roots[0].path(),
            &[op("b.md", LinkAction::remove)],
            LinkOrigin::manual,
        )
        .unwrap();
        links::apply_operations(
            roots[1].path(),
            &[op("c.md", LinkAction::add)],
            LinkOrigin::agent,
        )
        .unwrap();
        links::apply_operations(
            roots[2].path(),
            &[op("d.md", LinkAction::add)],
            LinkOrigin::manual,
        )
        .unwrap();
        for (index, root) in roots.iter().enumerate() {
            filetime::set_file_mtime(
                root.path().join(crate::link_operations::RELATIVE_PATH),
                filetime::FileTime::from_unix_time(100 - index as i64, 0),
            )
            .unwrap();
        }
        for _ in 0..2 {
            sync_test_pair(
                &endpoints[1],
                roots[1].path(),
                &endpoints[0],
                roots[0].path(),
            )
            .await;
            sync_test_pair(
                &endpoints[2],
                roots[2].path(),
                &endpoints[1],
                roots[1].path(),
            )
            .await;
            sync_test_pair(
                &endpoints[0],
                roots[0].path(),
                &endpoints[2],
                roots[2].path(),
            )
            .await;
        }
        let expected = links::graph_links(roots[0].path()).unwrap();
        assert_eq!(expected.len(), 2);
        assert!(expected
            .iter()
            .any(|edge| edge.target == "c.md" && edge.origin == LinkOrigin::agent));
        assert!(expected
            .iter()
            .any(|edge| edge.target == "d.md" && edge.origin == LinkOrigin::manual));
        for root in &roots {
            assert_eq!(links::graph_links(root.path()).unwrap(), expected);
            assert!(
                !write_sync_content(
                    root.path(),
                    crate::link_operations::RELATIVE_PATH,
                    &stale_operations,
                    None
                )
                .unwrap()
                .changed
            );
            write_sync_content(root.path(), links::LINKS_REL_PATH, &stale_projection, None)
                .unwrap();
            assert_eq!(links::graph_links(root.path()).unwrap(), expected);
        }
        // After restart, no cached in-memory state is needed to prevent resurrection.
        assert_eq!(
            sync_test_pair(
                &endpoints[1],
                roots[1].path(),
                &endpoints[0],
                roots[0].path()
            )
            .await,
            0
        );
        for endpoint in endpoints {
            endpoint.close().await;
        }
    }

    async fn ep_accept(endpoint: &Endpoint) -> iroh::endpoint::Incoming {
        endpoint.accept().await.expect("endpoint fechado")
    }

    #[tokio::test]
    async fn three_real_devices_converge_markdown_references_and_a_user_edit_through_offline_moves()
    {
        let roots = [
            tempfile::tempdir().unwrap(),
            tempfile::tempdir().unwrap(),
            tempfile::tempdir().unwrap(),
        ];
        let endpoints = [
            bind_endpoint().await,
            bind_endpoint().await,
            bind_endpoint().await,
        ];
        let baseline = "É 🙂 [**plano**](target.md#seção \"Título\")\n[[folder/target#etapa|alias]]\n[referência][id]\n\n[id]: <target.md#ref> 'título'\n\n`[exemplo](target.md)`\n";
        for (index, root) in roots.iter().enumerate() {
            fs::create_dir_all(root.path().join("folder")).unwrap();
            fs::write(root.path().join("folder/source.md"), baseline).unwrap();
            fs::write(root.path().join("folder/target.md"), "# Destino\n").unwrap();
            crate::catalog_sync::prepare(
                root.path(),
                &CrdtManager::new(),
                &format!("device-{index}"),
            )
            .unwrap();
        }
        for index in 1..3 {
            sync_test_pair(
                &endpoints[index],
                roots[index].path(),
                &endpoints[0],
                roots[0].path(),
            )
            .await;
        }
        crate::structural::rename(
            roots[0].path(),
            "folder",
            "moved",
            &CrdtManager::new(),
            "device-0",
        )
        .unwrap();
        crate::structural::rename(
            roots[1].path(),
            "folder/target.md",
            "target.md",
            &CrdtManager::new(),
            "device-1",
        )
        .unwrap();
        CrdtManager::new()
            .replace_note_text(
                roots[2].path(),
                "folder/source.md",
                &format!("Edição offline 🙂\n{baseline}"),
            )
            .unwrap();
        crate::structural::rename(
            roots[2].path(),
            "folder/source.md",
            "folder/renamed.md",
            &CrdtManager::new(),
            "device-2",
        )
        .unwrap();
        for _ in 0..3 {
            sync_test_pair(
                &endpoints[1],
                roots[1].path(),
                &endpoints[0],
                roots[0].path(),
            )
            .await;
            sync_test_pair(
                &endpoints[2],
                roots[2].path(),
                &endpoints[1],
                roots[1].path(),
            )
            .await;
            sync_test_pair(
                &endpoints[0],
                roots[0].path(),
                &endpoints[2],
                roots[2].path(),
            )
            .await;
        }
        let expected = baseline
            .replace("(target.md#seção", "(../target.md#seção")
            .replace("[[folder/target#etapa", "[[target#etapa")
            .replace("<target.md#ref>", "<../target.md#ref>");
        for root in &roots {
            assert_eq!(
                vault::read_note(root.path(), "moved/renamed.md").unwrap(),
                format!("Edição offline 🙂\n{expected}")
            );
            let notes = vault::list_vault_items(root.path())
                .unwrap()
                .into_iter()
                .filter(|item| !item.is_dir)
                .collect::<Vec<_>>();
            assert_eq!(
                notes.len(),
                2,
                "reference maintenance is not a competing user edit"
            );
            let edges = crate::links::graph_links(root.path()).unwrap();
            assert_eq!(edges.len(), 1);
            assert_eq!(edges[0].source, "moved/renamed.md");
            assert_eq!(edges[0].target, "target.md");
        }
        assert_eq!(
            sync_test_pair(
                &endpoints[1],
                roots[1].path(),
                &endpoints[0],
                roots[0].path()
            )
            .await,
            0
        );
        for endpoint in endpoints {
            endpoint.close().await;
        }
    }

    #[tokio::test]
    async fn three_real_devices_keep_map_identities_through_offline_folder_and_note_moves() {
        use crate::links::{self, LinkAction, LinkOperation, LinkOrigin};
        let roots = [
            tempfile::tempdir().unwrap(),
            tempfile::tempdir().unwrap(),
            tempfile::tempdir().unwrap(),
        ];
        let endpoints = [
            bind_endpoint().await,
            bind_endpoint().await,
            bind_endpoint().await,
        ];
        for (index, root) in roots.iter().enumerate() {
            fs::create_dir_all(root.path().join("folder")).unwrap();
            for name in ["folder/source.md", "folder/target.md", "extra.md"] {
                fs::write(root.path().join(name), format!("# {name}\n")).unwrap();
            }
            crate::catalog_sync::prepare(
                root.path(),
                &CrdtManager::new(),
                &format!("device-{index}"),
            )
            .unwrap();
        }
        links::apply_operations(
            roots[0].path(),
            &[LinkOperation {
                source: "folder/source.md".into(),
                target: "folder/target.md".into(),
                action: LinkAction::add,
            }],
            LinkOrigin::manual,
        )
        .unwrap();
        for index in 1..3 {
            sync_test_pair(
                &endpoints[index],
                roots[index].path(),
                &endpoints[0],
                roots[0].path(),
            )
            .await;
        }
        let stale = fs::read(roots[0].path().join(links::LINKS_REL_PATH)).unwrap();
        crate::structural::rename(
            roots[0].path(),
            "folder",
            "moved",
            &CrdtManager::new(),
            "device-0",
        )
        .unwrap();
        links::apply_operations(
            roots[1].path(),
            &[LinkOperation {
                source: "folder/source.md".into(),
                target: "extra.md".into(),
                action: LinkAction::add,
            }],
            LinkOrigin::agent,
        )
        .unwrap();
        crate::structural::rename(
            roots[1].path(),
            "folder/target.md",
            "target.md",
            &CrdtManager::new(),
            "device-1",
        )
        .unwrap();
        crate::structural::rename(
            roots[2].path(),
            "folder/source.md",
            "folder/renamed.md",
            &CrdtManager::new(),
            "device-2",
        )
        .unwrap();
        for _ in 0..2 {
            sync_test_pair(
                &endpoints[1],
                roots[1].path(),
                &endpoints[0],
                roots[0].path(),
            )
            .await;
            sync_test_pair(
                &endpoints[2],
                roots[2].path(),
                &endpoints[1],
                roots[1].path(),
            )
            .await;
            sync_test_pair(
                &endpoints[0],
                roots[0].path(),
                &endpoints[2],
                roots[2].path(),
            )
            .await;
        }
        for root in &roots {
            let edges = links::graph_links(root.path()).unwrap();
            assert_eq!(edges.len(), 2);
            assert!(edges.iter().all(|edge| edge.source == "moved/renamed.md"));
            assert!(edges
                .iter()
                .any(|edge| edge.target == "target.md" && edge.origin == LinkOrigin::manual));
            assert!(edges
                .iter()
                .any(|edge| edge.target == "extra.md" && edge.origin == LinkOrigin::agent));
        }
        links::apply_operations(
            roots[0].path(),
            &[LinkOperation {
                source: "moved/renamed.md".into(),
                target: "target.md".into(),
                action: LinkAction::remove,
            }],
            LinkOrigin::manual,
        )
        .unwrap();
        for index in 1..3 {
            sync_test_pair(
                &endpoints[index],
                roots[index].path(),
                &endpoints[0],
                roots[0].path(),
            )
            .await;
        }
        for root in &roots {
            links::merge_sync(root.path(), links::LINKS_REL_PATH, &stale).unwrap();
            let edges = links::graph_links(root.path()).unwrap();
            assert_eq!(edges.len(), 1);
            assert_eq!(edges[0].target, "extra.md");
        }
        for endpoint in endpoints {
            endpoint.close().await;
        }
    }

    #[tokio::test]
    async fn three_real_devices_keep_a_new_note_in_a_folder_that_left_a_deleted_one() {
        let roots = [(); 3].map(|_| tempfile::tempdir().unwrap());
        let endpoints = [
            bind_endpoint().await,
            bind_endpoint().await,
            bind_endpoint().await,
        ];
        let manager = CrdtManager::new();
        for (index, root) in roots.iter().enumerate() {
            fs::create_dir_all(root.path().join("y/C")).unwrap();
            fs::write(root.path().join("y/C/old.md"), "old\n").unwrap();
            crate::catalog_sync::prepare(root.path(), &manager, &format!("device-{index}"))
                .unwrap();
        }
        crate::structural::rename(roots[0].path(), "y/C", "C", &manager, "device-0").unwrap();
        crate::creation::create(
            roots[0].path(),
            "C/new.md",
            Some("made meanwhile\n"),
            &manager,
            "device-0",
        )
        .unwrap();
        crate::catalog_sync::delete(roots[1].path(), "y", &manager, "device-1").unwrap();
        for (dialer, server) in [(1, 0), (2, 1), (0, 2)] {
            sync_test_pair(
                &endpoints[dialer],
                roots[dialer].path(),
                &endpoints[server],
                roots[server].path(),
            )
            .await;
        }
        for (index, root) in roots.iter().enumerate() {
            let files: Vec<_> = vault::list_vault_items(root.path())
                .unwrap()
                .into_iter()
                .filter(|entry| !entry.is_dir)
                .map(|entry| entry.path)
                .collect();
            assert_eq!(files, ["C/new.md"], "device {index}");
            assert_eq!(
                vault::read_note(root.path(), "C/new.md").unwrap(),
                "made meanwhile\n"
            );
        }
        for endpoint in endpoints {
            endpoint.close().await;
        }
    }

    #[tokio::test]
    async fn three_real_devices_apply_offline_deletions_before_files_and_keep_concurrent_edits() {
        let roots = [
            tempfile::tempdir().unwrap(),
            tempfile::tempdir().unwrap(),
            tempfile::tempdir().unwrap(),
        ];
        let endpoints = [
            bind_endpoint().await,
            bind_endpoint().await,
            bind_endpoint().await,
        ];
        for (index, root) in roots.iter().enumerate() {
            fs::create_dir_all(root.path().join("folder")).unwrap();
            fs::write(root.path().join("folder/task.md"), "baseline\n").unwrap();
            crate::catalog_sync::prepare(
                root.path(),
                &CrdtManager::new(),
                &format!("device-{index}"),
            )
            .unwrap();
            CrdtManager::new()
                .get_or_create_doc(root.path(), "folder/task.md")
                .unwrap();
        }
        let note_id = crate::catalog::load(roots[0].path())
            .unwrap()
            .resolve()
            .unwrap()
            .values()
            .find(|entry| !entry.is_dir)
            .unwrap()
            .id
            .clone();
        let stale_catalog = crate::catalog::load(roots[2].path()).unwrap();
        crate::catalog_sync::delete(roots[0].path(), "folder", &CrdtManager::new(), "device-0")
            .unwrap();
        CrdtManager::new()
            .replace_note_text(
                roots[1].path(),
                "folder/task.md",
                "baseline\noffline edit\n",
            )
            .unwrap();
        crate::structural::rename(
            roots[2].path(),
            "folder",
            "renamed",
            &CrdtManager::new(),
            "device-2",
        )
        .unwrap();
        for _ in 0..2 {
            sync_test_pair(
                &endpoints[1],
                roots[1].path(),
                &endpoints[0],
                roots[0].path(),
            )
            .await;
            sync_test_pair(
                &endpoints[2],
                roots[2].path(),
                &endpoints[1],
                roots[1].path(),
            )
            .await;
            sync_test_pair(
                &endpoints[0],
                roots[0].path(),
                &endpoints[2],
                roots[2].path(),
            )
            .await;
        }
        for (index, root) in roots.iter().enumerate() {
            assert!(!root.path().join("folder/task.md").exists());
            assert!(!root.path().join("renamed/task.md").exists());
            let entries = crate::catalog::load(root.path())
                .unwrap()
                .resolve()
                .unwrap();
            assert!(entries[&note_id].deleted());
            let copies = vault::list_vault_items(root.path())
                .unwrap()
                .into_iter()
                .filter(|entry| !entry.is_dir)
                .collect::<Vec<_>>();
            assert_eq!(
                copies.len(),
                1,
                "replica {index} should have one review copy"
            );
            assert_eq!(
                vault::read_note(root.path(), &copies[0].path).unwrap(),
                "baseline\noffline edit\n"
            );
            crate::catalog_sync::merge(
                root.path(),
                &CrdtManager::new(),
                &stale_catalog,
                &format!("device-{index}"),
            )
            .unwrap();
            assert!(!root.path().join("folder/task.md").exists());
            let snapshot = crate::catalog::load(root.path()).unwrap();
            assert!(
                snapshot
                    .acknowledgements
                    .keys()
                    .filter(|id| !id.starts_with("device-"))
                    .count()
                    >= 2
            );
        }
        // Recreating the same filename intentionally is a different identity.
        fs::create_dir_all(roots[0].path().join("folder")).unwrap();
        vault::create_note(
            roots[0].path(),
            "folder/task.md",
            Some("fresh note\n"),
            "en-US",
        )
        .unwrap();
        for index in 1..3 {
            sync_test_pair(
                &endpoints[index],
                roots[index].path(),
                &endpoints[0],
                roots[0].path(),
            )
            .await;
        }
        for root in &roots {
            assert_eq!(
                vault::read_note(root.path(), "folder/task.md").unwrap(),
                "fresh note\n"
            );
            let catalog = crate::catalog::load(root.path())
                .unwrap()
                .resolve()
                .unwrap();
            assert!(catalog[&note_id].deleted());
            assert!(catalog.values().any(|entry| !entry.deleted()
                && entry.path == "folder/task.md"
                && entry.id != note_id));
        }
        for endpoint in endpoints {
            endpoint.close().await;
        }
    }

    #[test]
    fn delayed_updates_route_by_identity_and_never_edit_a_recreated_filename() {
        use yrs::{ReadTxn, StateVector, Text};
        let root = tempfile::tempdir().unwrap();
        let manager = CrdtManager::new();
        fs::write(root.path().join("note.md"), "baseline\n").unwrap();
        let catalog = crate::catalog_sync::prepare(root.path(), &manager, "local").unwrap();
        let id = catalog
            .resolve()
            .unwrap()
            .values()
            .find(|entry| !entry.is_dir)
            .unwrap()
            .id
            .clone();
        let baseline = manager.get_or_create_doc(root.path(), "note.md").unwrap();
        let remote = yrs::Doc::new();
        remote
            .transact_mut()
            .apply_update(yrs::Update::decode_v1(&baseline).unwrap())
            .unwrap();
        remote
            .get_or_insert_text("content")
            .push(&mut remote.transact_mut(), "late edit\n");
        let update = remote.transact().encode_diff_v1(&StateVector::default());
        crate::structural::rename(root.path(), "note.md", "moved.md", &manager, "local").unwrap();
        apply_identified_update(root.path(), &id, "note.md", &update, &manager, None).unwrap();
        assert_eq!(
            vault::read_note(root.path(), "moved.md").unwrap(),
            "baseline\nlate edit\n"
        );
        assert!(!root.path().join("note.md").exists());
        crate::catalog_sync::delete(root.path(), "moved.md", &manager, "local").unwrap();
        vault::create_note(root.path(), "moved.md", Some("fresh\n"), "en-US").unwrap();
        remote
            .get_or_insert_text("content")
            .push(&mut remote.transact_mut(), "later edit\n");
        let newer = remote.transact().encode_diff_v1(&StateVector::default());
        apply_identified_update(root.path(), &id, "note.md", &newer, &manager, None).unwrap();
        assert_eq!(
            vault::read_note(root.path(), "moved.md").unwrap(),
            "fresh\n"
        );
        assert!(!crate::catalog_sync::delete_legacy(
            root.path(),
            "moved.md",
            &manager,
            "legacy peer"
        )
        .unwrap());
        assert_eq!(
            vault::read_note(root.path(), "moved.md").unwrap(),
            "fresh\n"
        );
        let copies = vault::list_vault_items(root.path())
            .unwrap()
            .into_iter()
            .filter(|entry| entry.path.contains("deleted conflict"))
            .collect::<Vec<_>>();
        assert_eq!(copies.len(), 1);
        assert_eq!(
            vault::read_note(root.path(), &copies[0].path).unwrap(),
            "baseline\nlate edit\nlater edit\n"
        );
        assert!(
            write_identified_content(root.path(), &id, "unrelated.md", b"wrong", None).is_err()
        );
        let packet = Packet::IdentifiedPut {
            entry_id: id,
            meta: NoteMeta {
                path: "note.md".into(),
                modified_ms: 0,
                size: 2,
                hash: blake3::hash(b"ok").to_hex().to_string(),
            },
            content_base64: STANDARD.encode(b"bad"),
        };
        assert!(unpack_identified_content(packet, true, true, true).is_err());
    }

    #[tokio::test]
    async fn two_real_devices_preserve_an_unobserved_child_of_a_deleted_folder() {
        let a = tempfile::tempdir().unwrap();
        let b = tempfile::tempdir().unwrap();
        let ea = bind_endpoint().await;
        let eb = bind_endpoint().await;
        for root in [a.path(), b.path()] {
            fs::create_dir_all(root.join("folder")).unwrap();
            fs::write(root.join("folder/baseline.md"), "baseline").unwrap();
            crate::catalog_sync::prepare(root, &CrdtManager::new(), "local").unwrap();
        }
        vault::create_note(
            b.path(),
            "folder/offline.md",
            Some("new offline child\n"),
            "en-US",
        )
        .unwrap();
        crate::catalog_sync::delete(a.path(), "folder", &CrdtManager::new(), "A").unwrap();
        sync_test_pair(&eb, b.path(), &ea, a.path()).await;
        sync_test_pair(&ea, a.path(), &eb, b.path()).await;
        for root in [a.path(), b.path()] {
            assert!(!root.join("folder").exists());
            let notes = vault::list_vault_items(root)
                .unwrap()
                .into_iter()
                .filter(|item| !item.is_dir)
                .collect::<Vec<_>>();
            assert_eq!(notes.len(), 1);
            assert_eq!(
                vault::read_note(root, &notes[0].path).unwrap(),
                "new offline child\n"
            );
            assert!(notes[0].path.contains("deleted conflict"));
        }
        ea.close().await;
        eb.close().await;
    }

    #[tokio::test]
    async fn v4_fallback_keeps_durable_map_operations_without_structural_packets() {
        let a = tempfile::tempdir().unwrap();
        let b = tempfile::tempdir().unwrap();
        fs::write(a.path().join("a.md"), "A").unwrap();
        fs::write(a.path().join("b.md"), "B").unwrap();
        crate::links::apply_operations(
            a.path(),
            &[crate::links::LinkOperation {
                source: "a.md".into(),
                target: "b.md".into(),
                action: crate::links::LinkAction::add,
            }],
            crate::links::LinkOrigin::agent,
        )
        .unwrap();
        let server = Endpoint::builder(presets::N0)
            .secret_key(SecretKey::generate())
            .alpns(vec![METADATA_ALPN.to_vec()])
            .bind()
            .await
            .unwrap();
        let client = bind_endpoint().await;
        let peer = peer_of(&server, "v4 peer");
        let root = a.path().to_path_buf();
        let accept = server.clone();
        let responder = tokio::spawn(async move {
            loop {
                let Ok(connection) = ep_accept(&accept).await.await else {
                    continue;
                };
                let (mut send, mut recv) = connection.accept_bi().await.unwrap();
                let Packet::Manifest(manifest) = recv_packet(&mut recv).await.unwrap() else {
                    panic!("v4 must begin with a manifest");
                };
                serve_sync(&mut send, &mut recv, &root, manifest, None, true, true)
                    .await
                    .unwrap();
                break;
            }
        });
        tokio::time::timeout(
            Duration::from_secs(30),
            dial_sync(client.clone(), b.path().to_path_buf(), peer, None),
        )
        .await
        .unwrap()
        .unwrap();
        responder.await.unwrap();
        assert_eq!(crate::links::graph_links(b.path()).unwrap().len(), 1);
        assert!(b
            .path()
            .join(crate::link_operations::RELATIVE_PATH)
            .exists());
        assert!(!b.path().join(crate::catalog::RELATIVE_PATH).exists());
        server.close().await;
        client.close().await;
    }
}
