export const sessionKey = tab => tab.cli_session_id ? `session:${tab.cli_session_id}` : tab.id;

// Mirrors the host limit, which counts only terminals whose process is still running.
export const TERMINAL_LIMIT = 12;
export const liveTerminalCount = tabs => tabs.filter(tab => tab.kind === "terminal" && !tab.closed).length;

export function unassignedTerminalTabs(tabs, projects, projectGroups = []) {
  const folders = new Set(projects.flatMap(path => projectGroups.find(group => group.workspace === path)?.folders || [path]));
  return tabs.filter(tab => tab.kind === "terminal" && !folders.has(tab.workspace));
}

export const SESSION_PREVIEW_LIMIT = 5;

// A collapsed project shows its first rows, plus the open one wherever it sits:
// a finished turn drops its row back to its first-seen place, and the terminal
// a notification opened must still be findable in its project.
export function previewSessionRows(rows, active, showAll, limit = SESSION_PREVIEW_LIMIT) {
  return showAll ? rows : rows.filter((row, index) => index < limit || (active && row.id === active));
}

export function projectSessionRows(tabs, sessions, saved, manualOrder, baseline) {
  // Index catalog lookups once. Large projects otherwise rescan every session
  // for each tab, row, and manual rank. Maps keep the first match, preserving
  // the find()/indexOf() semantics used before.
  const sessionsByID = new Map();
  for (const session of sessions) if (!sessionsByID.has(session.id)) sessionsByID.set(session.id, session);
  const live = tabs.filter(tab => !tab.closed || !sessionsByID.has(tab.cli_session_id));
  const liveBySession = new Map();
  for (const tab of live) if (!liveBySession.has(tab.cli_session_id)) liveBySession.set(tab.cli_session_id, tab);
  const rows = [
    ...sessions.map(session => liveBySession.get(session.id) || ({
      id: `session:${session.id}`, kind: "terminal", workspace: session.workspace,
      title: session.title, cli_session_id: session.id, historySession: session,
      claudeAccountNumber: session.claudeAccountNumber,
    })),
    ...live.filter(tab => !sessionsByID.has(tab.cli_session_id)),
  ].map(tab => {
    const session = sessionsByID.get(tab.cli_session_id);
    return { ...tab, claudeAccountNumber: session?.account_id ? session.claudeAccountNumber : tab.claudeAccountNumber,
      sessionActive: Boolean(session?.active),
      sessionPaused: Boolean(session?.paused),
      sessionWorktree: session?.worktree || tab.worktree || "",
      sessionRunningElsewhere: Boolean(tab.historySession && session?.running && !session.paused),
      sessionClaudeDesktop: Boolean(tab.historySession && session?.running && session?.claude_desktop),
      sessionPinned: Boolean(session ? session.pinned : saved[tab.id]?.pinned) };
  });
  for (const row of rows) if (!baseline.has(sessionKey(row))) baseline.set(sessionKey(row), baseline.size);
  if (Array.isArray(manualOrder)) {
    const ranks = new Map();
    manualOrder.forEach((key, index) => { if (!ranks.has(key)) ranks.set(key, index); });
    const rank = row => ranks.get(sessionKey(row)) ?? manualOrder.length;
    rows.sort((a, b) => rank(a) - rank(b) || baseline.get(sessionKey(a)) - baseline.get(sessionKey(b)));
  } else rows.sort((a, b) =>
    Number(b.sessionActive) - Number(a.sessionActive) || Number(b.sessionPinned) - Number(a.sessionPinned) ||
    baseline.get(sessionKey(a)) - baseline.get(sessionKey(b)));
  return rows;
}
