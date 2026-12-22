package backend

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"lownotes/internal/updates"
)

// updatePolicy asks the package managers, on Linux: once is enough.
var updatePolicy = sync.OnceValue(updates.Detect)

// foundUpdates are the ones the interface has not closed. It looks for a new
// version every minute, and keeps one at most.
type foundUpdates struct {
	mu   sync.Mutex
	last int
	open map[int]*foundUpdate
}

type foundUpdate struct {
	release *updates.Release
	mu      sync.Mutex // one download or installation at a time
	data    []byte     // verified
	context context.Context
	close   context.CancelFunc
}

func (f *foundUpdates) add(release *updates.Release) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open == nil {
		f.open = map[int]*foundUpdate{}
	}
	f.last++
	update := &foundUpdate{release: release}
	update.context, update.close = context.WithCancel(context.Background())
	f.open[f.last] = update
	return f.last
}

func (f *foundUpdates) get(id int) (*foundUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if update := f.open[id]; update != nil {
		return update, nil
	}
	return nil, errors.New("this update is no longer open")
}

// remove also ends its download.
func (f *foundUpdates) remove(id int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if update := f.open[id]; update != nil {
		update.close()
		delete(f.open, id)
	}
}

// within limits what is waited for; 0 is no limit.
func within(parent context.Context, milliseconds int64) (context.Context, context.CancelFunc) {
	if milliseconds <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, time.Duration(milliseconds)*time.Millisecond)
}

type updateArgs struct {
	ID      int
	Timeout int64 // milliseconds
}

func (u *foundUpdate) download(a *App, args updateArgs) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.data != nil {
		return nil
	}
	ctx, cancel := within(u.context, args.Timeout)
	defer cancel()
	var told time.Time
	data, err := u.release.Download(ctx, func(received, total int64) {
		if now := time.Now(); received == 0 || received == total || now.Sub(told) > 100*time.Millisecond {
			told = now
			a.host.Emit("update:progress", map[string]any{"id": args.ID, "received": received, "total": total})
		}
	})
	if err == nil {
		u.data = data
	}
	return err
}

var updateCommands = map[string]handler{
	"get_update_policy": cmd(func(*App, struct{}) (any, error) { return updatePolicy(), nil }),
	"check_external_update": cmd(func(a *App, _ struct{}) (any, error) {
		if updatePolicy().CanInstall {
			return nil, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		notice, err := updates.Look(ctx, Version, updatePolicy())
		if notice == nil {
			return nil, err
		}
		return notice, err
	}),
	"update_check": cmd(func(a *App, args updateArgs) (any, error) {
		if !updatePolicy().CanInstall {
			return nil, nil
		}
		ctx, cancel := within(context.Background(), args.Timeout)
		defer cancel()
		release, err := updates.Check(ctx, Version, updatePolicy())
		if release == nil {
			return nil, err
		}
		return map[string]any{"id": a.updates.add(release), "version": release.Version, "body": release.Notes}, nil
	}),
	"update_download": cmd(func(a *App, args updateArgs) (any, error) {
		update, err := a.updates.get(args.ID)
		if err != nil {
			return nil, err
		}
		return nil, update.download(a, args)
	}),
	// The answer is true when the installer waits for LowNotes to end, which
	// begins then; otherwise the interface starts the new version.
	"update_install": cmd(func(a *App, args updateArgs) (any, error) {
		update, err := a.updates.get(args.ID)
		if err != nil {
			return nil, err
		}
		update.mu.Lock()
		defer update.mu.Unlock()
		if update.data == nil {
			return nil, errors.New("the update was not downloaded")
		}
		slog.Info("updates: installing", "version", update.release.Version)
		leave, err := update.release.Install(update.data)
		if err != nil {
			slog.Error("updates: not installed", "error", err)
			return nil, err
		}
		if leave {
			a.host.Quit()
		}
		return leave, nil
	}),
	"update_close": cmd(func(a *App, args updateArgs) (any, error) { a.updates.remove(args.ID); return nil, nil }),
}
