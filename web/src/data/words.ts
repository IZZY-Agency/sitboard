// The page's words for pull and merge requests, in one place. A GitHub pull
// request and a GitLab merge request are the same thing on the board; the
// words follow the forge of the one they name, and the general words (column
// hints, the Teams column) name both only once the board has a GitLab merge
// request (Snapshot.gitlabHosts not empty). With GitHub only, every word is
// the one the page used before GitLab.
//
// The general words ("pull and merge requests", "pull or merge request",
// "approval needed") are the wording chosen for GitLab;
// each lives here once so a different choice is a one-line change.
import type { Forge, PullRequest, StartMode, StartTerminal, StartTool } from '../contract.gen';

/** True when the board shows GitLab merge requests (Index.gitlabHosts). */
export function hasGitLab(gitlabHosts: readonly string[]): boolean {
  return gitlabHosts.length > 0;
}

/** "pull request" or "merge request", for one of them. */
export function requestWord(forge: Forge): string {
  return forge === 'gitlab' ? 'merge request' : 'pull request';
}

/** "GitHub" or "GitLab": where one of them lives. */
export function forgeName(forge: Forge): string {
  return forge === 'gitlab' ? 'GitLab' : 'GitHub';
}

/** One of them, either forge: "pull request", or "pull or merge request" once GitLab is on the board. */
export function anyRequest(gitlab: boolean): string {
  return gitlab ? 'pull or merge request' : 'pull request';
}

/** Several of them, either forge, as a heading: the Teams column, a card's list. */
export function requestsHeading(gitlab: boolean): string {
  return gitlab ? 'Pull and merge requests' : 'Pull requests';
}

/** The hidden words after a linked number: " (merge request, opens in a new tab)". */
export function requestLinkHint(forge: Forge): string {
  return ` (${requestWord(forge)}, opens in a new tab)`;
}

/**
 * The review words on a card's line, "" for none. GitHub keeps its words
 * ("changes requested", "approved"; a review still required says nothing).
 * GitLab has approvals only: "approved", or "approval needed" where its
 * rules ask for one; it never requests changes, so that says nothing.
 */
export function reviewWords(pr: Pick<PullRequest, 'forge' | 'review'>): string {
  if (pr.review === 'approved') return 'approved';
  if (pr.forge === 'gitlab') return pr.review === 'review_required' ? 'approval needed' : '';
  return pr.review === 'changes_requested' ? 'changes requested' : '';
}

/** The catch-up's word for an opened one: "PR opened" or "MR opened". */
export function openedWord(forge: Forge): string {
  return forge === 'gitlab' ? 'MR opened' : 'PR opened';
}

/**
 * About's privacy line. Without GitLab it is the line the page always had.
 * Once the server reads GitLab it names only the forges it reads: GitLab
 * alone, or both when GitHub is read too.
 */
export function privacyLine(reads: { github: boolean; gitlab: boolean }): string {
  if (!reads.gitlab) return 'Runs only on this machine. Nothing is sent anywhere; GitHub is read through your own gh.';
  return reads.github
    ? 'Runs only on this machine. Nothing is sent anywhere; GitHub and GitLab are read through your own gh and glab.'
    : 'Runs only on this machine. Nothing is sent anywhere; GitLab is read through your own glab.';
}

/** A forge's source is read: switched on and found (answering or failing). */
export function sourceRead(sources: readonly { kind: string; state: string }[], kind: 'github' | 'gitlab'): boolean {
  return sources.some((s) => s.kind === kind && (s.state === 'ok' || s.state === 'failing'));
}

/** The In review column's hint. */
export function inReviewHint(gitlab: boolean): string {
  return `Stopped with an open ${anyRequest(gitlab)}.`;
}

/** The In review column's words when it is empty. */
export function inReviewEmpty(gitlab: boolean): string {
  return `Empty right now. An agent lands here when it stops while one of its ${anyRequest(gitlab)}s is still open.`;
}

/** The Done column's hint. */
export function doneHint(gitlab: boolean): string {
  return `Every ${anyRequest(gitlab)} it opened is merged or closed.`;
}

// Issues and the agents on them (0.6.0). "No agent seen", never "unclaimed"
// or "nobody": sitboard sees only the agents on this board, and only their
// pull requests and their own gh or glab issue commands.

/** The Agent filter's choices, in the order shown. */
export const AGENT_FILTER = [
  { value: 'any', label: 'Any' },
  { value: 'none', label: 'No agent seen' },
  { value: 'with', label: 'With an agent' },
] as const;

/** What a row says when no agent on the board is on the issue or looked at it. */
export const NO_AGENT_SEEN = 'no agent seen';

/** An agent tag's relation, after the card's name: its pull request closes the issue, or its own command named it. */
export function agentRelation(kind: 'closes' | 'looked'): string {
  return kind === 'closes' ? 'on it' : 'looked at';
}

/** A tile's line: "2 with no agent seen". */
export function noAgentSeenText(n: number): string {
  return `${n} with no agent seen`;
}

/** The heading of the pinned issues that lead a repository. */
export const PINNED_HEADING = 'Pinned';

/** A pinned issue outside the listed ones: still open, or the forge did not say. */
export const PINNED_OUTSIDE = 'pinned · not in the listed 30';

/** A pinned issue outside the listed ones that the forge reports closed. */
export const PINNED_CLOSED = 'closed since you pinned it';

/** The star's name for assistive tech; its pressed state says whether it is pinned. */
export function pinLabel(n: number): string {
  return `Pin issue #${n}`;
}

/** The note the Issues panel shows while pins are not saved (Issues.unsaved), worded as Catch-up's. */
export const PINS_UNSAVED_BEFORE = 'Nothing here is saved: sitboard runs with ';
export const PINS_UNSAVED_AFTER = ', or could not write its state file when it started, so what you pin lasts until it stops.';

// Starting an agent on an issue (#34). sitboard opens a NEW terminal session
// that shows the start command and runs it only on the owner's Enter there;
// it types nothing. Every word after a start says the session waits for
// Enter there.

/** The tool a start runs, by name. */
export function toolName(t: StartTool): string {
  return t === 'claude' ? 'Claude Code' : 'Codex';
}

/** A start mode, by name: the owner's own permission setting, or plan. */
export function modeName(m: StartMode): string {
  return m === 'plan' ? 'plan' : 'your setting';
}

/** The button that sends a start: the terminal it opens a session in, or showing the command to copy. */
export function startButton(t: StartTerminal): string {
  return t === 'copy' ? 'Show command' : `Open in ${t}`;
}

/** What a start opens in each terminal: agterm a session, tmux a window. */
function startPlace(t: 'agterm' | 'tmux'): string {
  return t === 'tmux' ? 'tmux window' : 'agterm session';
}

/** After a start, first, in strong type: the new session is open, or may be (the terminal did not answer). */
export function startOpened(t: 'agterm' | 'tmux', opened: 'new' | 'maybe'): string {
  return `A new ${startPlace(t)} ${opened === 'maybe' ? 'may be' : 'is'} open:`;
}

/** After a start, then: the session shows the command and runs it only on the owner's Enter there. */
export function startWaits(tool: StartTool, opened: 'new' | 'maybe'): string {
  return `${opened === 'maybe' ? 'if so, it' : 'it'} shows the command and waits for your Enter there to start ${toolName(tool)}; Ctrl-C there cancels.`;
}

/** The row's link on an issue with no agent seen. */
export const START_LINK = 'start an agent';

/** The row's tag while its start's result is shown: where the new session waits for Enter. */
export function startWaitsTag(t: 'agterm' | 'tmux', opened: 'new' | 'maybe'): string {
  return `${opened === 'maybe' ? 'may wait' : 'waits'} in ${t}`;
}

/** The worktree box: Claude Code works in issue-N (reused when an earlier start made it), Codex names its own. */
export function worktreeLabel(tool: StartTool, n: number): string {
  return tool === 'claude' ? `the worktree issue-${n} (the one from an earlier start, if it exists)` : 'a worktree of its own: Codex names its worktree itself';
}

/** Over the command before a start: where it is shown, and that it runs only on Enter. */
export function startPreview(t: StartTerminal, folder: string): string {
  return t === 'copy' ? `The command to run in ${folder}:` : `A new ${startPlace(t)} in ${folder} shows this and runs it on your Enter:`;
}

/** Under the command after a start. */
export function startAfter(folder: string, n: number): string {
  return `In ${folder}. A second start of #${n} waits a minute.`;
}

/** The copy block's lead, in strong type. */
export const NO_TERMINAL = 'No terminal to open:';

/** Why nothing opened when a start asked for terminal t answers the command to copy: t was found not ready before anything was made. */
export function notReady(t: 'agterm' | 'tmux'): string {
  return `${t} could not open a session now`;
}

/** Why nothing opened, after the copy block's lead: the server's words, or that no terminal was found ('' from it). */
export function noTerminalWhy(why: string): string {
  return why || 'sitboard found neither agterm nor tmux';
}

/** The copy block's words after the lead: why nothing opened ('' when no terminal was found), and where to run it. */
export function noTerminalText(why: string, folder: string): string {
  return ` ${noTerminalWhy(why)}. Run this in ${folder}:`;
}

/** How long the page waits for sitboard's answer to a start or a preview. */
export const START_WAIT_SECONDS = 20;

/** The note of a start that got no answer in time: a session may be open. */
export function startLate(t: 'agterm' | 'tmux'): string {
  return `sitboard did not answer within ${START_WAIT_SECONDS} seconds: look in ${t} before you start again`;
}

/** A preview that got no answer in time. */
export const START_LATE_PREVIEW = `sitboard did not answer within ${START_WAIT_SECONDS} seconds`;

/** Why the server holds a start (its 429 answer): another start is out, one was asked for a moment ago (no agent runs before the Enter in its session), or not said. */
export type StartHold = 'busy' | 'recent' | '';

/** What the form says while the server holds a start: why, as far as its answer tells, and for how long. */
export function startHeld(why: StartHold, seconds: number): string {
  const wait = `${seconds} second${seconds === 1 ? '' : 's'}`;
  if (why === 'busy') return `Another start is under way: sitboard takes the next start in ${wait}.`;
  if (why === 'recent') return `A start was asked for a moment ago: sitboard takes the next one in ${wait}.`;
  return `sitboard holds starts for a moment: it takes the next start in ${wait}.`;
}

/** After a start whose answer names another command than the one approved: no copy is offered. */
export const START_DIFFERS_COPY = 'sitboard answered a different command from the one shown before, so it is not offered to copy. Read it before you run anything.';
export const START_DIFFERS_OPEN = 'The new session shows a different command from the one shown before: read it there before you press Enter.';

/** What the form says when no tool can start. */
export const NO_START_TOOL = 'Neither Claude Code nor Codex was found on this machine.';

/** What the form says when this tab lost its key. */
export const START_UNAUTHORIZED = 'This tab lost its key: open the link sitboard printed in the terminal when it started.';
export const LOOKED_AT = 'looked at';

/** A repository's note when the Agent filter "No agent seen" leaves none of its listed issues (" in 0.5.0" or ""). */
export function everySeenText(inMilestone: string): string {
  return `Every listed issue${inMilestone} has been seen by an agent.`;
}

/** A repository's note when the Agent filter "With an agent" leaves none of its listed issues. */
export function noneSeenText(inMilestone: string): string {
  return `No listed issue${inMilestone} has been seen by an agent.`;
}

/** A repository's note when the Agent filter leaves none because its issues were not judged yet. */
export function agentsUnknownText(inMilestone: string): string {
  return `Which agents are on the listed issues${inMilestone} is not known yet.`;
}
