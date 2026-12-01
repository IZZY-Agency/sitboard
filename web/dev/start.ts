// Dev harness only: sample answers of the start routes (#34), never part of
// the build. ?start= picks the case: agterm (the default: agterm, tmux and
// copy, both tools), tmux (no agterm), copy (no terminal), closed (agterm
// made nothing: the command to copy, with the server's note), unready (agterm
// is offered but answers the command to copy with no note), maybe (agterm
// did not answer: a session may be open), behind (open, but not shown in
// front), held (the server's hold after a start), busy (its hold while
// another start is out), late (no answer in time: a session may be open), seen (an agent is on the issue now),
// codex (only Codex is on the machine), slow (the start's answer takes 20 seconds, to see a start that is out),
// differs (the session shows another command than the one previewed). The command is built as
// internal/startcmd builds it, from the sample repository and number only.
import type { IssueStartOptions, IssueStartRequest } from '../src/contract.gen';
import type { StartAnswer, StartClient } from '../src/data/start';

export const STARTS = ['agterm', 'tmux', 'copy', 'closed', 'unready', 'maybe', 'behind', 'held', 'busy', 'late', 'seen', 'codex', 'slow', 'differs'] as const;
export type StartCase = (typeof STARTS)[number];

function sampleOptions(c: StartCase): IssueStartOptions {
  const claude = { tool: 'claude' as const, modes: ['default' as const, 'plan' as const] };
  const codex = { tool: 'codex' as const, modes: ['default' as const] };
  return {
    terminals: c === 'copy' ? ['copy'] : c === 'tmux' ? ['tmux', 'copy'] : ['agterm', 'tmux', 'copy'],
    tools: c === 'codex' ? [codex] : [claude, codex],
  };
}

/** The start command for req, as internal/startcmd writes it: every word single-quoted. */
export function sampleCommand(req: IssueStartRequest): string {
  const words: string[] = [req.tool];
  if (req.mode === 'plan') words.push('--permission-mode', 'plan');
  if (req.worktree) words.push(...(req.tool === 'claude' ? ['--worktree', `issue-${req.number}`] : ['--worktree']));
  words.push(`Work on issue #${req.number} of ${req.repo}.`);
  return words.map((w) => `'${w}'`).join(' ');
}

export function startClient(c: StartCase): StartClient {
  const wait = () => new Promise((r) => setTimeout(r, 400));
  return {
    async options() {
      await wait();
      return { ok: true, options: sampleOptions(c) };
    },
    async start(req): Promise<StartAnswer> {
      await wait();
      const command = sampleCommand(req);
      const copy = (note: string): StartAnswer => ({ ok: true, started: { terminal: 'copy', command, opened: 'none', note } });
      if (req.terminal !== 'copy') {
        if (c === 'closed') return copy('no agterm window is open');
        if (c === 'unready') return copy('');
        if (c === 'maybe') return { ok: true, started: { terminal: req.terminal, command, opened: 'maybe', note: `${req.terminal} did not answer: a new session may be open, waiting for Enter` } };
        if (c === 'behind') return { ok: true, started: { terminal: req.terminal, command, opened: 'new', note: 'the new session is open but could not be shown in front' } };
        if (c === 'held') return { ok: false, kind: 'held', seconds: 42, why: 'recent' };
        if (c === 'busy') return { ok: false, kind: 'held', seconds: 5, why: 'busy' };
        if (c === 'late') return { ok: false, kind: 'late' };
        if (c === 'slow') await new Promise((r) => setTimeout(r, 20_000));
        if (c === 'differs') return { ok: true, started: { terminal: req.terminal, command: sampleCommand({ ...req, mode: 'plan' }), opened: 'new', note: '' } };
      }
      if (c === 'seen') return { ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true };
      return req.terminal === 'copy' ? copy('') : { ok: true, started: { terminal: req.terminal, command, opened: 'new', note: '' } };
    },
  };
}
