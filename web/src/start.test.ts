import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import App from './App.svelte';
import { card, project, snapshot } from './test/fixtures';
import { feedOf, recordActions, render, settle } from './test/render';
import type { IssueStartOptions, IssueStartRequest, Issues, OpenIssue, Project, RepoIssues } from './contract.gen';
import type { IssuesClient, ListedIssue } from './data/issues';
import type { StartAnswer, StartClient } from './data/start';

let r: ReturnType<typeof render> | null = null;
afterEach(() => {
  r?.destroy();
  r = null;
  vi.restoreAllMocks();
  vi.useRealTimers();
});
beforeEach(() => localStorage.clear());

const REPO = 'example-org/example-repo';
const KEY = REPO;

const withRepo = (p: Project): Project => ({ ...p, repo: REPO, repoForge: 'github', repoHost: 'github.com', issuesKey: KEY, openIssues: { known: true, open: 3 } });
const PA = withRepo(project('p_a', 'alpha'));
const PA2 = withRepo(project('p_a2', 'alpha-web'));
const CARDS = [card({ id: 'claude:a', projectId: 'p_a' }), card({ id: 'claude:a2', projectId: 'p_a2' })];

const issue = (n: number, over: Partial<OpenIssue> = {}): OpenIssue => ({ number: n, title: `Sample issue ${n}`, url: `https://github.com/${REPO}/issues/${n}`, milestone: '', labels: [], agents: [], pinned: false, ...over });
const repoList = (issues: OpenIssue[]): RepoIssues => ({ forge: 'github', host: 'github.com', repo: REPO, key: KEY, state: 'ok', open: issues.length, issues, pinned: [] });
// #48 no agent seen; #33 has the board's card on it; #5 not judged (the server sent no agents; the client marks it).
const LIST: Issues = {
  state: 'ready',
  unsaved: false,
  rev: 1,
  freshMs: 60_000,
  asOf: '2026-11-17T09:58:00Z',
  repos: [repoList([issue(48), issue(33, { agents: [{ cardId: 'claude:a', kind: 'closes' }] }), { ...issue(5), unjudged: true } as ListedIssue])],
};
// What the issues client answers now: a test changes it to have the next read see another list.
let list: Issues = LIST;
beforeEach(() => (list = LIST));
const ALL: IssueStartOptions ={ terminals: ['agterm', 'tmux', 'copy'], tools: [{ tool: 'claude', modes: ['default', 'plan'] }, { tool: 'codex', modes: ['default'] }] };
const cmd = (req: IssueStartRequest) => `'${req.tool}'${req.mode === 'plan' ? " '--permission-mode' 'plan'" : ''}${req.worktree ? " '--worktree'" : ''} 'Work on issue #${req.number} of ${req.repo}.'`;

function starter(
  options: IssueStartOptions,
  answer: (req: IssueStartRequest) => StartAnswer | Promise<StartAnswer> = (req) => ({ ok: true, started: { terminal: req.terminal, command: cmd(req), opened: 'new', note: '' } }),
  preview: (req: IssueStartRequest) => StartAnswer | Promise<StartAnswer> = (req) => ({ ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: '' } }),
) {
  const sent: IssueStartRequest[] = [];
  const client: StartClient = {
    options: async () => ({ ok: true, options }),
    start: async (req) => {
      sent.push(req);
      return req.terminal === 'copy' ? preview(req) : answer(req);
    },
  };
  return { client, sent, starts: () => sent.filter((s) => s.terminal !== 'copy') };
}

function app(options: IssueStartOptions, answer?: (req: IssueStartRequest) => StartAnswer | Promise<StartAnswer>, projects = [PA], preview?: (req: IssueStartRequest) => StartAnswer | Promise<StartAnswer>) {
  const loads: string[] = [];
  const issues: IssuesClient = {
    async load() {
      loads.push('load');
      return { ok: true, issues: list };
    },
  };
  const s = starter(options, answer, preview);
  const f = feedOf({ conn: 'live', snapshot: snapshot(CARDS, projects, { issues: { state: 'ready', asOf: LIST.asOf, open: 3, rev: 1, noAgent: 1 } }) });
  r = render(App, { feed: f.feed, actions: recordActions().actions, issues, start: s.client });
  // A snapshot whose issues rev moved: the open panel reads the list again.
  const moved = (rev: number, ps = projects) => f.push({ conn: 'live', snapshot: snapshot(CARDS, ps, { issues: { state: 'ready', asOf: LIST.asOf, open: 3, rev, noAgent: 0 } }) });
  return { ...s, loads, moved, lost: () => f.push({ conn: 'unauthorized', snapshot: null }) };
}

const row = (n: number) => [...document.querySelectorAll<HTMLElement>('#issues-panel li.it')].find((li) => li.querySelector('.num')?.textContent?.startsWith(`#${n}`))!;
const link = (n: number) => row(n)?.querySelector<HTMLButtonElement>('button.go') ?? null;
const block = () => document.querySelector<HTMLElement>('#issues-panel .start');
const button = (text: string) => [...(block()?.querySelectorAll<HTMLButtonElement>('button') ?? [])].find((b) => b.textContent?.trim() === text) ?? null;
const chip = (text: string) => [...(block()?.querySelectorAll<HTMLButtonElement>('button.chip') ?? [])].find((b) => b.textContent?.trim() === text) ?? null;

async function openPanel() {
  await settle();
  document.querySelector<HTMLButtonElement>('header button.issues')!.click();
  await settle();
}
async function openForm(n = 48) {
  await openPanel();
  link(n)!.click();
  await settle();
}

describe('Start an agent on an issue', () => {
  it('offers a start only on a listed issue with no agent seen', async () => {
    app(ALL);
    await openPanel();
    expect(link(48)?.textContent?.trim()).toBe('start an agent on issue #48');
    expect(link(48)?.getAttribute('aria-expanded')).toBe('false');
    expect(link(33)).toBeNull();
    expect(link(5)).toBeNull();
    expect(block()).toBeNull();
  });

  it('opens the choices under the row, with the defaults and the command the server would type', async () => {
    const s = app(ALL);
    await openForm();
    expect(link(48)?.getAttribute('aria-expanded')).toBe('true');
    expect(row(48).contains(block())).toBe(true);
    // One clone on the board: no folder asked.
    expect(block()!.textContent).not.toContain('Folder');
    expect(chip('Claude Code')?.getAttribute('aria-pressed')).toBe('true');
    expect(chip('your setting')?.getAttribute('aria-pressed')).toBe('true');
    expect(block()!.querySelector<HTMLInputElement>('input[type=checkbox]')?.checked).toBe(true);
    expect(block()!.querySelector('label.check')?.textContent?.trim()).toBe('the worktree issue-48 (the one from an earlier start, if it exists)');
    expect(block()!.textContent).not.toMatch(/new worktree/i);
    expect(block()!.textContent).toContain('A new agterm session in ~/projects/alpha shows this and runs it on your Enter:');
    expect(block()!.querySelector('.cmd')?.textContent).toBe(`'claude' '--worktree' 'Work on issue #48 of ${REPO}.'`);
    expect(button('Open in agterm')).not.toBeNull();
    expect(s.starts()).toHaveLength(0);
  });

  // A folder whose name has two spaces in a row and one at the end: shown as the Leftovers sheet shows paths (F13).
  const SPACED = { ...PA2, name: 'alpha  web ', path: '~/projects/alpha  web ' };
  const SHOWN = '~/projects/alpha  web\\x20';
  const keeps = (el: Element | null | undefined) => (el ? getComputedStyle(el).whiteSpace : 'missing');

  it('keeps every space of a folder in the picker, the preview, the result and the top line (F13)', async () => {
    const s = app(ALL, (req) => ({ ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: '' } }), [PA, SPACED]);
    await openForm();
    const c = chip('alpha  web\\x20')!;
    expect(keeps(c)).toBe('pre-wrap');
    c.click();
    await settle();
    const hint = [...block()!.querySelectorAll('.hint')].find((h) => h.textContent?.includes(SHOWN));
    expect(hint?.textContent).toBe(`A new agterm session in ${SHOWN} shows this and runs it on your Enter:`);
    expect(keeps(hint)).toBe('pre-wrap');
    button('Open in agterm')!.click();
    await settle();
    const said = [...block()!.querySelectorAll('p')].find((p) => p.textContent?.includes(SHOWN));
    expect(said?.textContent).toBe(`No terminal to open: agterm could not open a session now. Run this in ${SHOWN}:`);
    expect(keeps(said)).toBe('pre-wrap');
    // Its row leaves: the top line names the folder the same way.
    list = { ...LIST, rev: 2, repos: [repoList([issue(33)])] };
    s.moved(2, [PA, SPACED]);
    await settle();
    const top = document.querySelector('#issues-panel .startline .said');
    expect(top?.textContent).toBe(`#48 of ${REPO}: No terminal to open: agterm could not open a session now. Run this in ${SHOWN}:`);
    expect(keeps(top)).toBe('pre-wrap');
  });

  it('keeps every space of a folder while a start is out and after it (F13)', async () => {
    let answer!: (a: StartAnswer) => void;
    app(ALL, () => new Promise<StartAnswer>((r) => (answer = r)), [PA, SPACED]);
    await openForm();
    chip('alpha  web\\x20')!.click();
    await settle();
    button('Open in agterm')!.click();
    await settle();
    const out = [...block()!.querySelectorAll('.hint')].find((h) => h.textContent?.includes(SHOWN));
    expect(out?.textContent).toBe(`A new agterm session in ${SHOWN} shows this and runs it on your Enter:`);
    answer({ ok: true, started: { terminal: 'agterm', command: `'claude' '--worktree' 'Work on issue #48 of ${REPO}.'`, opened: 'new', note: '' } });
    await settle();
    const after = block()!.querySelector('.done .hint');
    expect(after?.textContent).toBe(`In ${SHOWN}. A second start of #48 waits a minute.`);
    expect(keeps(after)).toBe('pre-wrap');
  });

  it('asks for the folder when the repository has several clones on the board', async () => {
    const s = app(ALL, undefined, [PA, PA2]);
    await openForm();
    expect(block()!.textContent).toContain('Folder');
    chip('alpha-web')!.click();
    await settle();
    expect(chip('alpha-web')?.getAttribute('aria-pressed')).toBe('true');
    expect(block()!.textContent).toContain('A new agterm session in ~/projects/alpha-web shows this and runs it on your Enter:');
    button('Open in agterm')!.click();
    await settle();
    expect(s.starts()[0].projectId).toBe('p_a2');
  });

  it('keeps the choices made when the issue is pinned and its row moves (G8)', async () => {
    app(ALL, undefined, [PA, PA2]);
    await openForm();
    chip('alpha-web')!.click();
    await settle();
    chip('Codex')!.click();
    await settle();
    // The server keeps the pin: the list read after it has #48 pinned.
    list = { ...LIST, rev: 2, repos: [repoList([issue(48, { pinned: true }), issue(33, { agents: [{ cardId: 'claude:a', kind: 'closes' }] })])] };
    row(48).querySelector<HTMLButtonElement>('button.pin')!.click();
    await settle();
    expect(row(48).querySelector('button.pin')?.getAttribute('aria-pressed')).toBe('true');
    expect(chip('alpha-web')?.getAttribute('aria-pressed')).toBe('true');
    expect(chip('Codex')?.getAttribute('aria-pressed')).toBe('true');
  });

  it('falls back to the first folder when the chosen one leaves the board, keeps that, and opens only on a fresh preview (G8, F7)', async () => {
    const copyOf = (req: IssueStartRequest): StartAnswer => ({ ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: '' } });
    let hold = false;
    const held: (() => void)[] = [];
    const s = app(ALL, undefined, [PA, PA2], (req) => (hold ? new Promise<StartAnswer>((r) => held.push(() => r(copyOf(req)))) : copyOf(req)));
    await openForm();
    chip('alpha-web')!.click();
    await settle();
    hold = true;
    s.moved(2, [PA]);
    await settle();
    expect(block()!.textContent).not.toContain('Folder');
    expect(block()!.textContent).toContain('A new agterm session in ~/projects/alpha shows this');
    // alpha was previewed before alpha-web was chosen; that answer is not taken for a fallback the board forced.
    expect(s.sent.filter((q) => q.terminal === 'copy' && q.projectId === 'p_a')).toHaveLength(2);
    expect(button('Open in agterm')?.disabled).toBe(true);
    held.forEach((f) => f());
    await settle();
    expect(button('Open in agterm')?.disabled).toBe(false);
    // The fallback is the choice now: alpha-web coming back is not picked again by itself.
    hold = false;
    s.moved(3, [PA, PA2]);
    await settle();
    expect(chip('alpha')?.getAttribute('aria-pressed')).toBe('true');
    expect(chip('alpha-web')?.getAttribute('aria-pressed')).toBe('false');
    button('Open in agterm')!.click();
    await settle();
    expect(s.starts()[0].projectId).toBe('p_a');
  });

  it('asks afresh for a default folder the board forced, though it was previewed before (F7)', async () => {
    const copyOf = (req: IssueStartRequest): StartAnswer => ({ ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: '' } });
    let hold = false;
    const s = app(ALL, undefined, [PA2], (req) => (hold ? new Promise<StartAnswer>(() => {}) : copyOf(req)));
    await openForm(); // alpha-web, the only folder, is previewed
    button('Cancel')!.click();
    await settle();
    s.moved(2, [PA, PA2]);
    await settle();
    link(48)!.click(); // no choice made: the first folder, alpha
    await settle();
    expect(chip('alpha')?.getAttribute('aria-pressed')).toBe('true');
    hold = true;
    s.moved(3, [PA2]); // alpha leaves: back to alpha-web, whose old preview is not taken
    await settle();
    expect(block()!.textContent).toContain('A new agterm session in ~/projects/alpha-web shows this');
    expect(s.sent.filter((q) => q.terminal === 'copy' && q.projectId === 'p_a2')).toHaveLength(2);
    expect(button('Open in agterm')?.disabled).toBe(true);
  });

  it('keeps showing what was sent while a start is out, though its folder left the board (G8)', async () => {
    let answer: (a: StartAnswer) => void = () => {};
    const s = app(ALL, () => new Promise<StartAnswer>((r) => (answer = r)), [PA, PA2]);
    await openForm();
    chip('alpha-web')!.click();
    await settle();
    chip('Codex')!.click();
    await settle();
    const line = block()!.querySelector('.cmd')?.textContent;
    button('Open in agterm')!.click();
    await settle();
    // The row's link pressed meanwhile clears the choices made; the start out stays, as sent.
    link(48)!.click();
    await settle();
    expect(chip('Codex')?.getAttribute('aria-pressed')).toBe('true');
    s.moved(2, [PA]);
    await settle();
    expect(block()!.textContent).toContain('A new agterm session in ~/projects/alpha-web shows this');
    expect(block()!.querySelector('.cmd')?.textContent).toBe(line);
    answer({ ok: true, started: { terminal: 'agterm', command: line!, opened: 'new', note: '' } });
    await settle();
    expect(block()!.textContent).toContain('In ~/projects/alpha-web.');
  });

  it('greys out plan for Codex and sends the choices made', async () => {
    const s = app(ALL);
    await openForm();
    chip('plan')!.click();
    await settle();
    chip('Codex')!.click();
    await settle();
    expect(chip('plan')?.disabled).toBe(true);
    expect(block()!.querySelector('label.check')?.textContent?.trim()).toBe('a worktree of its own: Codex names its worktree itself');
    expect(block()!.textContent).not.toMatch(/new worktree/i);
    expect(chip('your setting')?.getAttribute('aria-pressed')).toBe('true');
    block()!.querySelector<HTMLInputElement>('input[type=checkbox]')!.click();
    await settle();
    button('Open in agterm')!.click();
    await settle();
    expect(s.starts()).toEqual([{ forge: 'github', host: 'github.com', repo: REPO, key: KEY, number: 48, projectId: 'p_a', tool: 'codex', mode: 'default', worktree: false, terminal: 'agterm' }]);
  });

  it('says plainly after a start that a new session is open and waits for Enter there', async () => {
    app(ALL);
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    const text = block()!.textContent ?? '';
    expect(text).toContain('A new agterm session is open: it shows the command and waits for your Enter there to start Claude Code; Ctrl-C there cancels.');
    expect(document.querySelector('#issues-panel')!.textContent).not.toMatch(/\btyp(ed|es|ing)\b/i);
    expect(block()!.querySelector('.cmd')?.textContent).toBe(`'claude' '--worktree' 'Work on issue #48 of ${REPO}.'`);
    expect(row(48).querySelector('.waits')?.textContent).toBe('waits in agterm');
    expect(link(48)).toBeNull();
    button('Close')!.click();
    await settle();
    expect(block()).toBeNull();
    expect(link(48)).not.toBeNull();
  });

  it('shows the command to copy when no terminal can be opened', async () => {
    const write = vi.fn(async () => {});
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: write }, configurable: true });
    const s = app({ ...ALL, terminals: ['copy'] });
    await openForm();
    button('Show command')!.click();
    await settle();
    const text = block()!.textContent ?? '';
    expect(text).toContain('No terminal to open: sitboard found neither agterm nor tmux. Run this in ~/projects/alpha:');
    button('Copy command')!.click();
    await settle();
    expect(write).toHaveBeenCalledWith(`'claude' '--worktree' 'Work on issue #48 of ${REPO}.'`);
    expect(button('Copied')).not.toBeNull();
    expect(s.starts()).toHaveLength(0);
    // Show command uses the preview: one copy request in all (G2).
    expect(s.sent.filter((q) => q.terminal === 'copy')).toHaveLength(1);
  });

  it('locks the choices and keeps the approved line while a start is out (G3)', async () => {
    let answer: (a: StartAnswer) => void = () => {};
    app(ALL, () => new Promise<StartAnswer>((r) => (answer = r)), [PA, PA2]);
    await openForm();
    const line = block()!.querySelector('.cmd')?.textContent;
    button('Open in agterm')!.click();
    await settle();
    expect([...block()!.querySelectorAll<HTMLButtonElement>('button.chip')].every((b) => b.disabled)).toBe(true);
    expect(block()!.querySelector<HTMLInputElement>('input[type=checkbox]')?.disabled).toBe(true);
    expect(button('Cancel')?.disabled).toBe(true);
    expect(block()!.querySelector('.cmd')?.textContent).toBe(line);
    answer({ ok: true, started: { terminal: 'copy', command: "'claude' 'other'", opened: 'none', note: '' } });
    await settle();
    expect(block()!.querySelector('[role=alert]')?.textContent).toContain('a different command from the one shown before');
    expect(button('Copy command')).toBeNull();
  });

  it('says plainly when the new session shows another command than the one approved (G3)', async () => {
    app(ALL, () => ({ ok: true, started: { terminal: 'agterm', command: "'claude' 'other'", opened: 'new', note: '' } }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(block()!.querySelector('[role=alert]')?.textContent).toContain('The new session shows a different command from the one shown before');
  });

  it('shows a preview that failed with a way to ask again (G6)', async () => {
    let fail = true;
    const s = app(ALL, undefined, [PA], (req) =>
      fail ? { ok: false, kind: 'failed', message: 'sitboard did not answer' } : { ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: '' } },
    );
    await openForm();
    expect(block()!.querySelector('[role=alert]')?.textContent).toBe('sitboard did not answer');
    fail = false;
    button('Try again')!.click();
    await settle();
    expect(block()!.querySelector('.cmd')?.textContent).toBe(`'claude' '--worktree' 'Work on issue #48 of ${REPO}.'`);
    expect(s.sent.filter((q) => q.terminal === 'copy')).toHaveLength(2);
  });

  it('reads the list again when a preview finds it out of date (G6)', async () => {
    // Past a few asks the fake stops answering, so a page that asks again and again fails here instead of spinning.
    let asks = 0;
    const s = app(ALL, undefined, [PA], () =>
      ++asks > 3 ? new Promise<StartAnswer>(() => {}) : { ok: false, kind: 'refused', message: 'the issue list changed: it is read again', stale: true },
    );
    await openPanel();
    const before = s.loads.length;
    link(48)!.click();
    await settle();
    expect(block()!.querySelector('[role=alert]')?.textContent).toBe('the issue list changed: it is read again');
    expect(s.loads.length).toBeGreaterThan(before);
    expect(asks).toBe(1);
  });

  // Past a few asks the fakes below stop answering, so a page that asks again and again fails here instead of spinning.
  it('keeps a preview refusal under its row when the reload shows an agent on the issue, with no way to try again (F3)', async () => {
    let asks = 0;
    app(ALL, undefined, [PA], () => {
      if (++asks > 3) return new Promise<StartAnswer>(() => {});
      list = { ...LIST, rev: 2, repos: [repoList([issue(48, { agents: [{ cardId: 'claude:a', kind: 'closes' }] }), issue(33)])] };
      return { ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true };
    });
    await openForm();
    expect(link(48)).toBeNull();
    expect(row(48).contains(block())).toBe(true);
    expect(block()!.querySelector('[role=alert]')?.textContent).toBe('an agent is on this issue now');
    expect(button('Try again')).toBeNull();
    expect(asks).toBe(1);
    button('Close')!.click();
    await settle();
    expect(block()).toBeNull();
  });

  it('says a preview refusal at the top of the panel when the reload removes its row (F3)', async () => {
    let asks = 0;
    app(ALL, undefined, [PA], () => {
      if (++asks > 3) return new Promise<StartAnswer>(() => {});
      list = { ...LIST, rev: 2, repos: [repoList([issue(33)])] };
      return { ok: false, kind: 'refused', message: 'the issue is no longer listed', stale: true };
    });
    await openForm();
    expect(row(48)).toBeUndefined();
    const line = document.querySelector<HTMLElement>('#issues-panel .startline');
    expect(line?.textContent).toContain(`#48 of ${REPO}: the issue is no longer listed`);
    expect([...line!.querySelectorAll('button')].map((b) => b.textContent)).toEqual([`Close the start of #48 of ${REPO}`]); // no Try again
    expect(line!.textContent).not.toContain('Try again');
    expect(asks).toBe(1);
  });

  it('says a preview refusal once under a row that can still start, with Try again (F3)', async () => {
    let refuse = true;
    const s = app(ALL, undefined, [PA], (req) =>
      refuse ? { ok: false, kind: 'refused', message: 'that folder changed on the board: look again', stale: true } : { ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: '' } },
    );
    await openForm();
    expect([...block()!.querySelectorAll('[role=alert]')].map((a) => a.textContent)).toEqual(['that folder changed on the board: look again']);
    refuse = false;
    button('Try again')!.click();
    await settle();
    expect(block()!.querySelector('[role=alert]')).toBeNull();
    expect(block()!.querySelector('.cmd')?.textContent).toBe(`'claude' '--worktree' 'Work on issue #48 of ${REPO}.'`);
    expect(button('Open in agterm')?.disabled).toBe(false);
    expect(s.starts()).toHaveLength(0);
  });

  it('offers no start until the server previewed the command of the choices (G2)', async () => {
    const s = app(ALL, undefined, [PA], () => ({ ok: false, kind: 'failed', message: 'sitboard did not answer' }));
    await openForm();
    expect(block()!.querySelector('.cmd')).toBeNull();
    expect(button('Open in agterm')?.disabled).toBe(true);
    button('Open in agterm')!.click();
    await settle();
    expect(s.starts()).toHaveLength(0);
  });

  it('shows the command to copy when a terminal was offered but the start answers copy', async () => {
    const s = app(ALL, (req) => ({ ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: '' } }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(block()!.textContent).toContain('No terminal to open: agterm could not open a session now. Run this in ~/projects/alpha:');
    expect(button('Copy command')).not.toBeNull();
    expect(row(48).querySelector('.waits')).toBeNull();
    expect(s.starts()).toHaveLength(1);
  });

  it("offers the command to copy with the server's note when the terminal made nothing", async () => {
    app(ALL, (req) => ({ ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: 'no agterm window is open' } }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(block()!.textContent).toContain('No terminal to open: no agterm window is open. Run this in ~/projects/alpha:');
  });

  it('says a session may be open when the terminal did not answer, with the note', async () => {
    const note = 'agterm did not answer: a new session may be open, waiting for Enter';
    app(ALL, (req) => ({ ok: true, started: { terminal: 'agterm', command: cmd(req), opened: 'maybe', note } }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    const text = block()!.textContent ?? '';
    expect(text).toContain('A new agterm session may be open: if so, it shows the command and waits for your Enter there to start Claude Code; Ctrl-C there cancels.');
    expect(block()!.querySelector('.note')?.textContent).toBe(note);
    expect(row(48).querySelector('.waits')?.textContent).toBe('may wait in agterm');
  });

  it('says in amber that a session may be open when the start got no answer in time (G9)', async () => {
    const s = app(ALL, () => ({ ok: false, kind: 'late' }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(block()!.querySelector('.done.maybe')).not.toBeNull();
    expect(block()!.textContent).toContain('A new agterm session may be open:');
    expect(block()!.querySelector('.note')?.textContent).toBe('sitboard did not answer within 20 seconds: look in agterm before you start again');
    expect(row(48).querySelector('.waits')?.textContent).toBe('may wait in agterm');
    expect(s.starts()).toHaveLength(1);
  });

  it('shows the note of a session that is open but not in front', async () => {
    app(ALL, (req) => ({ ok: true, started: { terminal: req.terminal, command: cmd(req), opened: 'new', note: 'the new session is open but could not be shown in front' } }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(block()!.textContent).toContain('A new agterm session is open:');
    expect(block()!.querySelector('.note')?.textContent).toBe('the new session is open but could not be shown in front');
  });

  it('reads the list again when the server says the page is out of date', async () => {
    const s = app(ALL, () => ({ ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true }));
    await openForm();
    const before = s.loads.length;
    button('Open in agterm')!.click();
    await settle();
    expect(block()!.querySelector('[role=alert]')?.textContent).toContain('an agent is on this issue now');
    expect(s.loads.length).toBeGreaterThan(before);
  });

  it('keeps a refusal under its row when the row no longer offers a start (G7)', async () => {
    app(ALL, () => {
      list = { ...LIST, rev: 2, repos: [repoList([issue(48, { agents: [{ cardId: 'claude:a', kind: 'closes' }] }), issue(33)])] };
      return { ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true };
    });
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(link(48)).toBeNull();
    expect(row(48).contains(block())).toBe(true);
    expect(block()!.querySelector('[role=alert]')?.textContent).toBe('an agent is on this issue now');
    expect(button('Open in agterm')).toBeNull();
    button('Close')!.click();
    await settle();
    expect(block()).toBeNull();
  });

  it('keeps a start result under its row when the agent shows on the issue (G7)', async () => {
    const s = app(ALL);
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    list = { ...LIST, rev: 2, repos: [repoList([issue(48, { agents: [{ cardId: 'claude:a', kind: 'closes' }] }), issue(33)])] };
    s.moved(2);
    await settle();
    expect(row(48).querySelector('.ag')).not.toBeNull();
    expect(row(48).contains(block())).toBe(true);
    expect(block()!.textContent).toContain('A new agterm session is open:');
  });

  it.each([
    ['copy', { terminal: 'copy', command: "'claude' 'other'", opened: 'none', note: '' }, 'sitboard answered a different command from the one shown before, so it is not offered to copy.'],
    ['agterm', { terminal: 'agterm', command: "'claude' 'other'", opened: 'new', note: '' }, 'The new session shows a different command from the one shown before: read it there before you press Enter.'],
  ] as const)('keeps the different-command warning when the top of the panel says a %s answer, and asks to run nothing (F1)', async (_, started, warning) => {
    const s = app(ALL, () => {
      list = { ...LIST, rev: 2, repos: [repoList([issue(33)])] };
      return { ok: true, started: { ...started } };
    });
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    s.moved(2);
    await settle();
    expect(row(48)).toBeUndefined();
    const line = document.querySelector<HTMLElement>('#issues-panel .startline')!;
    expect(line.textContent).toContain(warning);
    expect(line.textContent).not.toMatch(/Run this|waits for your Enter/);
    expect(line.classList.contains('warn')).toBe(true);
  });

  it('says at the top of the panel a start that is out when its row leaves the list, then its answer (F4)', async () => {
    let answer!: (a: StartAnswer) => void;
    const s = app(ALL, () => new Promise<StartAnswer>((r) => (answer = r)));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(document.querySelector('#issues-panel .startline')).toBeNull(); // said under its row while listed
    list = { ...LIST, rev: 2, repos: [repoList([issue(33)])] };
    s.moved(2);
    await settle();
    expect(row(48)).toBeUndefined();
    const line = () => document.querySelector<HTMLElement>('#issues-panel .startline');
    expect(line()?.textContent).toContain(`#48 of ${REPO}: Opening…`);
    expect(line()!.classList.contains('warn')).toBe(false); // not a failure
    expect(line()!.querySelector('button')).toBeNull(); // nothing to close while it is out: its answer comes here
    answer({ ok: true, started: { terminal: 'agterm', command: `'claude' '--worktree' 'Work on issue #48 of ${REPO}.'`, opened: 'new', note: '' } });
    await settle();
    expect(line()?.textContent).toContain(`#48 of ${REPO}: A new agterm session is open:`);
    expect(s.starts()).toHaveLength(1);
  });

  it('keeps a refusal and its Cancel when no tool is left to choose (F5)', async () => {
    const opts: IssueStartOptions = { terminals: ['agterm', 'copy'], tools: [{ tool: 'claude', modes: ['default', 'plan'] }] };
    app(opts, () => {
      opts.tools = []; // the options read again after the refusal find no tool
      return { ok: false, kind: 'refused', message: 'Claude Code is not on this machine', stale: true };
    });
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(block()!.textContent).toContain('Neither Claude Code nor Codex was found on this machine.');
    expect(block()!.querySelector('[role=alert]')?.textContent).toBe('Claude Code is not on this machine');
    expect(button('Open in agterm')).toBeNull();
    button('Cancel')!.click();
    await settle();
    expect(block()).toBeNull();
  });

  it('never puts a start on the 0.6.0 pin that has the number of a listed issue (F6)', async () => {
    const legacy = issue(48, { title: '', url: '', pinned: true, legacy: true });
    list = { ...LIST, repos: [{ ...repoList([issue(48), issue(33)]), pinned: [legacy] }] };
    const s = app(ALL, () => ({ ok: false, kind: 'failed', message: 'sitboard could not start it' }));
    await openPanel();
    document.querySelector<HTMLButtonElement>(`#issues-panel button.go[data-start="${KEY}#48"]`)!.click();
    await settle();
    button('Open in agterm')!.click();
    await settle();
    const blocks = () => document.querySelectorAll('#issues-panel .start');
    expect(blocks()).toHaveLength(1); // under the listed row only
    expect(document.querySelector('#issues-panel .startline')).toBeNull();
    // The listed issue leaves; the old pin of the same number stays and does not hold the result.
    list = { ...LIST, rev: 2, repos: [{ ...repoList([issue(33)]), pinned: [legacy] }] };
    s.moved(2);
    await settle();
    expect(blocks()).toHaveLength(0);
    expect(document.querySelector('#issues-panel .startline')?.textContent).toContain(`#48 of ${REPO}: sitboard could not start it`);
  });

  it('keeps the note of a start that got no answer in time when the top of the panel says it (F8)', async () => {
    const s = app(ALL, () => {
      list = { ...LIST, rev: 2, repos: [repoList([issue(33)])] };
      return { ok: false, kind: 'late' };
    });
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    s.moved(2);
    await settle();
    expect(row(48)).toBeUndefined();
    const line = document.querySelector<HTMLElement>('#issues-panel .startline')!;
    expect(line.textContent).toContain('A new agterm session may be open: if so, it shows the command and waits for your Enter there to start Claude Code; Ctrl-C there cancels.');
    expect(line.textContent).toContain('sitboard did not answer within 20 seconds: look in agterm before you start again');
    expect(s.starts()).toHaveLength(1);
  });

  it('says a start result at the top of the panel when its row leaves the list (G7)', async () => {
    app(ALL, () => {
      list = { ...LIST, rev: 2, repos: [repoList([issue(33, { agents: [{ cardId: 'claude:a', kind: 'closes' }] })])] };
      return { ok: false, kind: 'refused', message: 'the issue list changed: it is read again', stale: true };
    });
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(row(48)).toBeUndefined();
    const line = document.querySelector<HTMLElement>('#issues-panel .startline');
    expect(line?.textContent).toContain(`#48 of ${REPO}: the issue list changed: it is read again`);
    line!.querySelector<HTMLButtonElement>('button')!.click();
    await settle();
    expect(document.querySelector('#issues-panel .startline')).toBeNull();
  });

  it('takes a lost key from a start as the page does: the list goes, with every start result (G11)', async () => {
    app(ALL, () => ({ ok: false, kind: 'unauthorized' }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    const panel = document.querySelector('#issues-panel')!;
    expect(panel.querySelector('[role=alert]')?.textContent).toContain('This tab lost its key');
    expect(row(48)).toBeUndefined();
    expect(panel.querySelector('.startline')).toBeNull();
  });

  it("drops the start results when another read loses the tab's key (G11)", async () => {
    const s = app(ALL);
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    expect(block()!.textContent).toContain('A new agterm session is open:');
    s.lost();
    await settle();
    expect(row(48)).toBeUndefined();
    expect(document.querySelector('#issues-panel .startline')).toBeNull();
  });

  it('says why and how long the server holds a start, with Open off until the wait is over (G10)', async () => {
    const s = app(ALL, () => ({ ok: false, kind: 'held', seconds: 42, why: 'busy' }));
    await openForm();
    // settle() waits on setTimeout: from here the fake clock is moved by hand.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    const tick = () => vi.advanceTimersByTimeAsync(0);
    button('Open in agterm')!.click();
    await tick();
    expect(block()!.querySelector('[role=alert]')?.textContent).toBe('Another start is under way: sitboard takes the next start in 42 seconds.');
    expect(button('Open in agterm')?.disabled).toBe(true);
    await vi.advanceTimersByTimeAsync(41_000);
    expect(button('Open in agterm')?.disabled).toBe(true);
    await vi.advanceTimersByTimeAsync(1_000);
    await tick();
    expect(button('Open in agterm')?.disabled).toBe(false);
    expect(block()!.querySelector('[role=alert]')).toBeNull();
    expect(s.starts()).toHaveLength(1);
  });

  it('says why Open is off when the form is opened again under a hold (F10)', async () => {
    const s = app(ALL, () => ({ ok: false, kind: 'held', seconds: 30, why: 'recent' }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    button('Cancel')!.click();
    await settle();
    link(48)!.click();
    await settle();
    expect(button('Open in agterm')?.disabled).toBe(true);
    expect(block()!.querySelector('[role=alert]')?.textContent).toMatch(/^A start was asked for a moment ago: sitboard takes the next one in (30|29) seconds\.$/);
    expect(s.starts()).toHaveLength(1);
  });

  it('closes the choices with Cancel or the link', async () => {
    app(ALL);
    await openForm();
    button('Cancel')!.click();
    await settle();
    expect(block()).toBeNull();
    link(48)!.click();
    await settle();
    expect(block()).not.toBeNull();
    link(48)!.click();
    await settle();
    expect(block()).toBeNull();
  });

  it('gives focus back to the row\'s start link when the choices or a result close (G12)', async () => {
    app(ALL);
    await openForm();
    button('Cancel')!.focus();
    button('Cancel')!.click();
    await settle();
    expect(document.activeElement).toBe(link(48));
    link(48)!.click();
    await settle();
    button('Open in agterm')!.click();
    await settle();
    button('Close')!.click();
    await settle();
    expect(document.activeElement).toBe(link(48));
  });

  it('gives focus to the panel when the row has no start link left (G12)', async () => {
    app(ALL, () => {
      list = { ...LIST, rev: 2, repos: [repoList([issue(48, { agents: [{ cardId: 'claude:a', kind: 'closes' }] }), issue(33)])] };
      return { ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true };
    });
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    button('Close')!.click();
    await settle();
    expect(document.activeElement).toBe(document.querySelector('#issues-panel'));
  });

  it('closes the choices, not the panel, on Escape inside them (G12)', async () => {
    app(ALL);
    await openForm();
    chip('Codex')!.focus();
    const esc = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
    chip('Codex')!.dispatchEvent(esc);
    await settle();
    expect(esc.defaultPrevented).toBe(true);
    expect(document.querySelector('#issues-panel')).not.toBeNull();
    expect(block()).toBeNull();
    expect(document.activeElement).toBe(link(48));
  });

  it('keeps the choices and the panel on Escape while a start is out (G12)', async () => {
    let answer: (a: StartAnswer) => void = () => {};
    app(ALL, () => new Promise<StartAnswer>((r) => (answer = r)));
    await openForm();
    chip('Codex')!.click();
    await settle();
    button('Open in agterm')!.click();
    await settle();
    // Not closed while it is out (F12, kept): Cancel is shown disabled, not a button that does nothing.
    const cancel = button('Cancel')!;
    expect(cancel.disabled).toBe(true);
    expect(getComputedStyle(cancel).opacity).toBe('0.45');
    chip('Codex')!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    await settle();
    expect(document.querySelector('#issues-panel')).not.toBeNull();
    expect(block()!.textContent).toContain('Open in agterm');
    answer({ ok: false, kind: 'refused', message: 'sitboard did not accept this start', stale: false });
    await settle();
    expect(block()!.querySelector('[role=alert]')?.textContent).toBe('sitboard did not accept this start');
    expect(chip('Codex')?.getAttribute('aria-pressed')).toBe('true');
  });

  it('wraps anywhere every text that can hold a path (G13)', async () => {
    app(ALL, (req) => ({ ok: true, started: { terminal: 'copy', command: cmd(req), opened: 'none', note: '' } }));
    await openForm();
    const wraps = (el: Element | null | undefined) => (el ? getComputedStyle(el).overflowWrap : 'missing');
    expect(wraps(block()!.querySelector('.hint'))).toBe('anywhere');
    button('Open in agterm')!.click();
    await settle();
    expect(wraps(block()!.querySelector('.copy p'))).toBe('anywhere');
    expect(wraps(block()!.querySelector('.cmd'))).toBe('anywhere');
  });

  it('wraps anywhere the note and the folder after a start (G13)', async () => {
    app(ALL, (req) => ({ ok: true, started: { terminal: 'agterm', command: cmd(req), opened: 'maybe', note: 'agterm did not answer' } }));
    await openForm();
    button('Open in agterm')!.click();
    await settle();
    const wraps = (el: Element | null | undefined) => (el ? getComputedStyle(el).overflowWrap : 'missing');
    expect(wraps(block()!.querySelector('.note'))).toBe('anywhere');
    expect(wraps(block()!.querySelector('.done .hint'))).toBe('anywhere');
    expect(wraps(block()!.querySelector('.done p'))).toBe('anywhere');
  });

  it('says when no tool can start', async () => {
    app({ terminals: ['agterm', 'copy'], tools: [] });
    await openForm();
    expect(block()!.textContent).toContain('Neither Claude Code nor Codex was found on this machine.');
    expect(button('Open in agterm')).toBeNull();
  });
});
