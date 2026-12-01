// Starting an agent on an issue (#34): the page reads what a start can use
// now (GET Paths.issueStartOptions) and sends ids and choices only (POST
// Paths.issueStart). The server opens a NEW terminal session running its
// launcher, which shows the start command and runs it only on the owner's
// Enter there (Ctrl-C cancels), or answers the command to copy. sitboard
// types nothing into any session. The page never sends a path, a command or
// prompt text.

import {
  Paths,
  type IssueStartOptions,
  type IssueStartRequest,
  type IssueStarted,
  type Project,
  type RepoIssues,
  type StartMode,
  type StartTerminal,
  type StartTool,
  StartModeValues,
  StartOpenedValues,
  StartTerminalValues,
  StartToolValues,
} from '../contract.gen';
import { showable } from './text';
import { START_WAIT_SECONDS, toolName, type StartHold } from './words';

/** What the owner picked for one start; the folder is a project on the board. */
export interface StartChoice {
  projectId: string;
  tool: StartTool;
  mode: StartMode;
  worktree: boolean;
  terminal: StartTerminal;
}

/** One issue's start, in the store: its key is the list key and the number. */
export function startKey(repoKey: string, number: number): string {
  return `${repoKey}#${number}`;
}

/** The folders a start on the repository can use: the board's projects whose issues key is its key, in board order. */
export function startFolders(repoKey: string, projects: readonly Project[]): Project[] {
  return repoKey ? projects.filter((p) => p.issuesKey === repoKey) : [];
}

/** The modes tool takes now, the owner's own setting first; none for a tool that is not there. */
export function modesOf(opts: IssueStartOptions, tool: StartTool): StartMode[] {
  return opts.tools.find((t) => t.tool === tool)?.modes ?? [];
}

/**
 * The choice a start begins with: Claude Code when it is there, the owner's
 * own permission setting, a worktree, the best terminal the server
 * reports (copy when there is none) and the first folder. Null when no tool
 * or no folder can start.
 */
export function defaultChoice(opts: IssueStartOptions, folders: readonly Project[]): StartChoice | null {
  const tool = opts.tools.find((t) => t.tool === 'claude')?.tool ?? opts.tools[0]?.tool;
  if (!tool || folders.length === 0) return null;
  return { projectId: folders[0].id, tool, mode: 'default', worktree: true, terminal: opts.terminals[0] ?? 'copy' };
}

/**
 * A choice made earlier, against the folders and options there are now: each
 * part still there stays, one that is gone takes the default's (and so needs
 * a new preview). The terminal is never picked: always the best one now.
 */
export function reconcile(c: StartChoice | null, opts: IssueStartOptions, folders: readonly Project[]): StartChoice | null {
  const d = defaultChoice(opts, folders);
  if (!d || !c) return d;
  const projectId = folders.some((f) => f.id === c.projectId) ? c.projectId : d.projectId;
  const tool = opts.tools.some((t) => t.tool === c.tool) ? c.tool : d.tool;
  const mode = modesOf(opts, tool).includes(c.mode) ? c.mode : 'default';
  return { projectId, tool, mode, worktree: c.worktree, terminal: d.terminal };
}

/** The choice with another tool: the mode stays only when that tool takes it. */
export function withTool(c: StartChoice, opts: IssueStartOptions, tool: StartTool): StartChoice {
  return { ...c, tool, mode: modesOf(opts, tool).includes(c.mode) ? c.mode : 'default' };
}

/** The request for a start: the repository as its list names it, the number, and the choices. */
export function startRequest(r: RepoIssues, number: number, c: StartChoice): IssueStartRequest {
  return { forge: r.forge, host: r.host, repo: r.repo, key: r.key, number, projectId: c.projectId, tool: c.tool, mode: c.mode, worktree: c.worktree, terminal: c.terminal };
}

export type StartOptionsLoad =
  | { ok: true; options: IssueStartOptions }
  | { ok: false; kind: 'unauthorized' }
  | { ok: false; kind: 'failed'; message: string };

export type StartAnswer =
  | { ok: true; started: IssueStarted }
  | { ok: false; kind: 'held'; seconds: number; why: StartHold } // 429: the server's hold; try again after seconds
  | { ok: false; kind: 'refused'; message: string; stale: boolean } // stale: the page's list or board is older than the server's
  | { ok: false; kind: 'unauthorized' }
  | { ok: false; kind: 'late' } // no whole answer within START_WAIT_SECONDS: the request was given up, and may have done its work
  | { ok: false; kind: 'failed'; message: string };

export interface StartClient {
  options(): Promise<StartOptionsLoad>;
  start(req: IssueStartRequest): Promise<StartAnswer>;
}

/** The server's hold when it names no wait: one start of any issue every five seconds. */
const HOLD_SECONDS = 5;

const isOf = <T extends string>(values: readonly T[], v: unknown): v is T => typeof v === 'string' && (values as readonly string[]).includes(v);

function readOptions(v: unknown): IssueStartOptions | null {
  const o = v as IssueStartOptions | null;
  if (!o || !Array.isArray(o.terminals) || !Array.isArray(o.tools)) return null;
  if (!o.terminals.every((t) => isOf(StartTerminalValues, t))) return null;
  const toolsOk = o.tools.every((t) => t && isOf(StartToolValues, t.tool) && Array.isArray(t.modes) && t.modes.every((m) => isOf(StartModeValues, m)));
  return toolsOk ? { terminals: o.terminals, tools: o.tools.map((t) => ({ tool: t.tool, modes: t.modes })) } : null;
}

/**
 * The command, shown and copied as it is: printable ASCII only (U+0020 to
 * U+007E) but the backslash, not blank. The server writes nothing else (internal/startcmd
 * quotes words of ASCII letters, digits and a few signs), so anything else is
 * not its line: braille blank and the like would look empty.
 */
const ascii = (s: unknown): s is string => typeof s === 'string' && /^[\x20-\x5b\x5d-\x7e]+$/.test(s) && s.trim() !== '';
/** The server's note: the Leftovers sheet's policy (showable), '' allowed. */
const note = (s: unknown): s is string => typeof s === 'string' && showable(s);

function readStarted(v: unknown): IssueStarted | null {
  const o = v as IssueStarted | null;
  if (!o || !isOf(StartTerminalValues, o.terminal) || !ascii(o.command)) return null;
  if (!isOf(StartOpenedValues, o.opened) || !note(o.note)) return null;
  return { terminal: o.terminal, command: o.command, opened: o.opened, note: o.note };
}

/**
 * An answer as its request allows it, or null: a copy request answers copy
 * with nothing opened; a terminal request answers that, or the terminal it
 * asked for with a session new or maybe open.
 */
function answers(req: IssueStartRequest, a: IssueStarted | null): IssueStarted | null {
  if (!a) return null;
  if (a.terminal === 'copy') return a.opened === 'none' ? a : null;
  return req.terminal === a.terminal && a.opened !== 'none' ? a : null;
}

/** Why the server holds a start, from its 429 answer's words (the server's start.go). */
function holdOf(why: string): StartHold {
  if (why === 'another start is under way') return 'busy';
  if (why.startsWith('a start was asked for a moment ago')) return 'recent';
  return '';
}

/** A refusal in the page's words: the route's 400, 404 and 409 answers. */
function refusal(status: number, why: string): StartAnswer {
  if (status === 404) {
    if (why === 'the issue is not listed') return { ok: false, kind: 'refused', message: 'the issue is no longer listed', stale: true };
    if (why === 'unknown project') return { ok: false, kind: 'refused', message: 'that folder is no longer on the board', stale: true };
    return { ok: false, kind: 'refused', message: 'its repository is no longer on the board', stale: true };
  }
  if (status === 409) {
    if (why === 'an agent is seen on this issue') return { ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true };
    if (why === 'the issue list changed') return { ok: false, kind: 'refused', message: 'the issue list changed: it is read again', stale: true };
    if (why === 'the project changed: look again') return { ok: false, kind: 'refused', message: 'that folder changed on the board: look again', stale: true };
    if (why === 'that folder is not a checkout of the repository') return { ok: false, kind: 'refused', message: why, stale: true };
    const tool = StartToolValues.find((t) => why === `${t} is not on this machine`);
    if (tool) return { ok: false, kind: 'refused', message: `${toolName(tool)} is not on this machine`, stale: true };
    return { ok: false, kind: 'refused', message: 'sitboard refused it', stale: true };
  }
  return { ok: false, kind: 'refused', message: 'sitboard did not accept this start', stale: false };
}

export function createStartClient(fetchFn: typeof fetch): StartClient {
  /** The request and the reading of its answer, given up after START_WAIT_SECONDS: 'late', never sent again here. */
  async function bounded(req: IssueStartRequest): Promise<StartAnswer> {
    const ctl = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const late = new Promise<StartAnswer>((resolve) => {
      timer = setTimeout(() => {
        ctl.abort();
        resolve({ ok: false, kind: 'late' });
      }, START_WAIT_SECONDS * 1000);
    });
    try {
      return await Promise.race([send(req, ctl.signal), late]);
    } finally {
      clearTimeout(timer);
    }
  }
  async function send(req: IssueStartRequest, signal: AbortSignal): Promise<StartAnswer> {
    let res: Response;
    try {
      res = await fetchFn(Paths.issueStart, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(req),
        signal,
      });
    } catch {
      return { ok: false, kind: 'failed', message: 'sitboard did not answer' };
    }
    if (res.ok) {
      const started = answers(req, readStarted(await res.json().catch(() => null)));
      return started ? { ok: true, started } : { ok: false, kind: 'failed', message: 'sitboard sent something unreadable' };
    }
    if (res.status === 401 || res.status === 403) return { ok: false, kind: 'unauthorized' };
    if (res.status === 429) {
      const s = Number.parseInt(res.headers.get('Retry-After') ?? '', 10);
      return { ok: false, kind: 'held', seconds: Number.isFinite(s) && s > 0 ? s : HOLD_SECONDS, why: holdOf((await res.text().catch(() => '')).trim()) };
    }
    const why = (await res.text().catch(() => '')).trim();
    if (res.status === 400 || res.status === 404 || res.status === 409) return refusal(res.status, why);
    if (res.status === 500) return { ok: false, kind: 'failed', message: 'sitboard could not start it' };
    return { ok: false, kind: 'failed', message: `sitboard answered ${res.status}` };
  }
  return {
    async options() {
      let res: Response;
      try {
        res = await fetchFn(Paths.issueStartOptions, { credentials: 'same-origin', headers: { Accept: 'application/json' } });
      } catch {
        return { ok: false, kind: 'failed', message: 'sitboard did not answer' };
      }
      if (res.status === 401 || res.status === 403) return { ok: false, kind: 'unauthorized' };
      if (!res.ok) return { ok: false, kind: 'failed', message: `sitboard answered ${res.status}` };
      const options = readOptions(await res.json().catch(() => null));
      return options ? { ok: true, options } : { ok: false, kind: 'failed', message: 'sitboard sent something unreadable' };
    },
    start: bounded,
  };
}
