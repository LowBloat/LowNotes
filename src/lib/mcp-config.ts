/** Configuration that points an MCP client at the `lownotes-mcp` bridge. */

/** `mcpServers` entry for Claude Desktop and Cursor, which share the format. */
export function mcpServersConfig(bridgePath: string): string {
  return JSON.stringify({ mcpServers: { lownotes: { command: bridgePath } } }, null, 2);
}

/** Claude Code command that registers the bridge for every project. */
export function claudeCodeCommand(bridgePath: string): string {
  return `claude mcp add --scope user lownotes -- ${shellQuote(bridgePath)}`;
}

/** Windows paths go in double quotes (cmd and PowerShell); others in single quotes. */
function shellQuote(path: string): string {
  if (/^[A-Za-z]:\\/.test(path)) return `"${path}"`;
  return `'${path.replace(/'/g, `'\\''`)}'`;
}

/** Names under which well-known apps connect. */
const APP_NAMES: Record<string, string> = {
  'claude-ai': 'Claude Desktop',
  'claude-code': 'Claude Code',
  'cursor-vscode': 'Cursor',
};

/** The name to show for an AI app; empty when it did not give one. */
export function mcpAppName(client: { name: string; title: string }): string {
  return client.title || (Object.hasOwn(APP_NAMES, client.name) ? APP_NAMES[client.name] : client.name);
}
