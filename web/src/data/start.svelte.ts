// The state of starts of agents on issues: what a start can use now (read
// again each time the choices open, since a terminal can come and go), and
// each issue's start: in flight, a new terminal session open (or maybe open)
// that shows the command and waits for the owner's Enter, the command to
// copy, held by the server, refused or failed. A start in flight is sent
// once however often it is pressed; one the server holds is not sent again
// before the hold ends. A terminal that made nothing answers the command to
// copy, with the server's note saying why.

import { SvelteMap } from 'svelte/reactivity';
import type { IssueStartOptions, IssueStartRequest, StartTool } from '../contract.gen';
import { startKey, type StartAnswer, type StartChoice, type StartClient } from './start';
import { exact } from './text';
import { NO_TERMINAL, noTerminalText, noTerminalWhy, notReady, START_DIFFERS_COPY, START_DIFFERS_OPEN, START_LATE_PREVIEW, START_UNAUTHORIZED, startHeld, startLate, startOpened, startWaits, type StartHold } from './words';

export type StartPhase =
  // In flight: the request, the command the owner approved and the folder it runs in, shown until the answer.
  | { phase: 'sending'; req: IssueStartRequest; line: string; folder: string }
  // A new session or window is open (opened 'new'), or may be (opened 'maybe': the terminal did not answer):
  // it shows the command and runs it on the owner's Enter there. note: the server's line, shown as it is, or ''.
  // differs: the answer's command is not the one approved at the click.
  | { phase: 'started'; terminal: 'agterm' | 'tmux'; tool: StartTool; number: number; command: string; folder: string; opened: 'new' | 'maybe'; note: string; differs?: true }
  // Nothing opened: the command to copy and run in folder. why: the reason the terminal did not open, '' when copy was asked for.
  | { phase: 'copy'; command: string; folder: string; why: string; differs?: true }
  // The server holds starts until until (clock ms): why as its answer says, and the wait in seconds when this was said.
  | { phase: 'held'; until: number; seconds: number; why: StartHold }
  // preview: the server refused the preview of the choices, not a start (asked again with Try again while the row can start).
  | { phase: 'refused'; message: string; stale: boolean; preview?: true }
  | { phase: 'failed'; message: string }
  | { phase: 'unauthorized' };

/** A shown result in one line of words: what the panel says of a start whose row is no longer listed. */
export function phaseLine(p: StartPhase): string {
  switch (p.phase) {
    case 'sending':
      return 'Opening…';
    // An answer with another command than the one approved: the warning, and no word to run it or wait for it.
    // The server's note (or the page's, after no answer in time) goes with it: look in the terminal before starting again.
    case 'started': {
      const said = p.differs ? `${startOpened(p.terminal, p.opened).replace(/:$/, '.')} ${START_DIFFERS_OPEN}` : `${startOpened(p.terminal, p.opened)} ${startWaits(p.tool, p.opened)}`;
      return p.note ? `${said} ${p.note}.` : said;
    }
    case 'copy':
      return p.differs ? `${NO_TERMINAL} ${noTerminalWhy(p.why)}. ${START_DIFFERS_COPY}` : `${NO_TERMINAL}${noTerminalText(p.why, exact(p.folder))}`;
    case 'held':
      return startHeld(p.why, p.seconds);
    case 'unauthorized':
      return START_UNAUTHORIZED;
    default:
      return p.message;
  }
}

export type StartOptionsStatus = 'idle' | 'loading' | 'ready' | 'failed' | 'unauthorized';

/** A failed answer's words. */
function failure(a: Exclude<StartAnswer, { ok: true }>): string {
  switch (a.kind) {
    case 'held':
      return startHeld(a.why, a.seconds);
    case 'unauthorized':
      return START_UNAUTHORIZED;
    case 'late':
      return START_LATE_PREVIEW;
    default:
      return a.message;
  }
}

export class StartState {
  options = $state<IssueStartOptions | null>(null);
  optionsStatus = $state<StartOptionsStatus>('idle');
  optionsError = $state('');
  /** Each issue's shown result, by startKey: what Cancel and Close clear. */
  issues = new SvelteMap<string, StartPhase>();
  // Apart from the shown result, so closing the choices never clears them:
  // the issues with a start in flight (one at a time, so the answer that
  // comes back is that start's), and the end of each issue's hold.
  #sending = new SvelteMap<string, { req: IssueStartRequest; line: string; folder: string }>();
  // The choices made on each issue, kept here so a row that moves (a pin) keeps them.
  #drafts = new SvelteMap<string, StartChoice>();
  #holds = new SvelteMap<string, { until: number; why: StartHold }>();

  #client: () => StartClient;
  #clock: () => number;
  #after: (ms: number, fn: () => void) => void;
  #reading: Promise<void> | null = null;
  // Counts the losses of the key: an answer asked for before the last one is dropped.
  #era = 0;
  // Each previewed choice's command, and the server's note (why nothing can open, when it says).
  #previews = new SvelteMap<string, { line: string; note: string }>();
  // Previews that failed, by request: their message, until asked again.
  #failedPreviews = new SvelteMap<string, string>();
  /** Called when a start route answers 401 or 403: the page's own lost-key handling. */
  onlost: () => void = () => {};

  /**
   * The tab's key is lost (here or in another read): what a start can use,
   * the choices, the previews and the results go. A start in flight and a
   * hold stay, so nothing is sent twice; every answer out now is dropped
   * when it comes (nothing shown, nothing read again), and its start is no
   * longer counted as in flight then.
   */
  lose(): void {
    this.#era++;
    this.#reading = null;
    this.options = null;
    this.optionsStatus = 'unauthorized';
    this.optionsError = '';
    this.issues.clear();
    this.#drafts.clear();
    this.#previews.clear();
    this.#failedPreviews.clear();
  }

  #lost(): void {
    this.lose();
    this.onlost();
  }

  /** Called when the server says the page's list or board is older than its own: read the list again. */
  onstale: () => void = () => {};
  #asking = new Set<string>();

  constructor(client: () => StartClient, clock: () => number = Date.now, after: (ms: number, fn: () => void) => void = (ms, fn) => void setTimeout(fn, ms)) {
    this.#client = client;
    this.#clock = clock;
    this.#after = after;
  }

  /** The server holds the issue's next start now: Open is off until the wait is over. */
  held(key: string): boolean {
    return this.#holds.has(key);
  }

  /**
   * The issue's hold as held words, with the seconds that remain now: what
   * the form says when its own held words were closed (Cancel) and the hold
   * still keeps Open off.
   */
  holdNow(key: string): Extract<StartPhase, { phase: 'held' }> | undefined {
    const hold = this.#holds.get(key);
    if (!hold) return undefined;
    return { phase: 'held', until: hold.until, seconds: Math.max(1, Math.ceil((hold.until - this.#clock()) / 1000)), why: hold.why };
  }

  /** Reads what a start can use now; a read that is out serves a second call. */
  loadOptions(): Promise<void> {
    if (this.#reading) return this.#reading;
    this.optionsStatus = 'loading';
    const era = this.#era;
    const reading: Promise<void> = this.#client()
      .options()
      .then((r) => {
        if (era !== this.#era) return;
        if (r.ok) {
          this.options = r.options;
          this.optionsStatus = 'ready';
          this.optionsError = '';
        } else if (r.kind === 'unauthorized') {
          this.#lost();
        } else {
          this.optionsStatus = 'failed';
          this.optionsError = r.message;
        }
      })
      .finally(() => {
        if (this.#reading === reading) this.#reading = null;
      });
    this.#reading = reading;
    return reading;
  }

  /**
   * Asks the server for the command a choice would type, before it is sent:
   * a copy request, which opens nothing and holds nothing, so the page shows
   * the server's own line and never builds one. Once per choice; the
   * terminal does not change the command.
   */
  async preview(req: IssueStartRequest): Promise<void> {
    const copy: IssueStartRequest = { ...req, terminal: 'copy' };
    const k = JSON.stringify(copy);
    if (this.#previews.has(k) || this.#failedPreviews.has(k) || this.#asking.has(k)) return;
    this.#asking.add(k);
    const era = this.#era;
    try {
      const a = await this.#client().start(copy);
      if (era !== this.#era) return;
      if (a.ok) this.#previews.set(k, { line: a.started.command, note: a.started.note });
      else if (a.kind === 'unauthorized') this.#lost();
      else {
        this.#failedPreviews.set(k, failure(a));
        // A refusal is the issue's, as a start's is: said under its row while listed, else at the top of the panel.
        if (a.kind === 'refused') this.issues.set(startKey(req.key, req.number), { phase: 'refused', message: a.message, stale: a.stale, preview: true });
        if (a.kind === 'refused' && a.stale) this.#stale();
      }
    } finally {
      this.#asking.delete(k);
    }
  }

  /** Why the preview of a choice failed, until it is asked again. */
  previewFailed(req: IssueStartRequest): string | undefined {
    return this.#failedPreviews.get(JSON.stringify({ ...req, terminal: 'copy' }));
  }

  /** Asks again for the preview of a choice that failed. */
  retryPreview(req: IssueStartRequest): Promise<void> {
    this.#failedPreviews.delete(JSON.stringify({ ...req, terminal: 'copy' }));
    const key = startKey(req.key, req.number);
    const p = this.issues.get(key);
    if (p?.phase === 'refused' && p.preview) this.issues.delete(key);
    return this.preview(req);
  }

  // The one path for the server saying the page is out of date: the list and the options are read again.
  #stale(): void {
    this.onstale();
    void this.loadOptions();
  }

  /** The command a choice would type, once the server said it. */
  previewOf(req: IssueStartRequest): string | undefined {
    return this.#previews.get(JSON.stringify({ ...req, terminal: 'copy' }))?.line;
  }

  phase(key: string): StartPhase | undefined {
    const out = this.#sending.get(key);
    if (out) return { phase: 'sending', ...out };
    return this.issues.get(key);
  }

  /** Every issue with a start out or a result shown, with its phase: what the panel says of those whose row is not listed. */
  shown(): [string, StartPhase][] {
    const keys = new Set([...this.#sending.keys(), ...this.issues.keys()]);
    return [...keys].flatMap((k) => {
      const p = this.phase(k);
      return p ? [[k, p] as [string, StartPhase]] : [];
    });
  }

  /** Clears the shown result and the choices made; a start in flight and a hold stay. */
  dismiss(key: string): void {
    this.issues.delete(key);
    this.#drafts.delete(key);
  }

  /** The choices made on an issue, as made: the form reconciles them with what there is now. */
  draft(key: string): StartChoice | undefined {
    return this.#drafts.get(key);
  }

  setDraft(key: string, c: StartChoice): void {
    this.#drafts.set(key, c);
  }

  /**
   * The board or the options took away part of the issue's choice: c, what
   * it fell back to, is the choice now, and the command of req (c's request)
   * is asked again, so an older preview never enables Open.
   */
  fallBack(key: string, c: StartChoice, req: IssueStartRequest): void {
    this.#drafts.set(key, c);
    const k = JSON.stringify({ ...req, terminal: 'copy' });
    this.#previews.delete(k);
    this.#failedPreviews.delete(k);
  }

  /**
   * Sends a start of the issue key, folder being its project's path for the
   * words. Only a choice whose command the server previewed goes: null
   * without it, or when a start of the issue is in flight already; the held
   * phase, unsent, while the server's hold lasts. A copy shows the previewed
   * command and sends nothing. Null too for an answer that comes after the
   * key was lost: it is dropped.
   */
  async start(key: string, req: IssueStartRequest, folder: string): Promise<StartPhase | null> {
    const seen = this.#previews.get(JSON.stringify({ ...req, terminal: 'copy' }));
    if (seen === undefined || this.#sending.has(key)) return null;
    const { line } = seen;
    if (req.terminal === 'copy') {
      // No launcher (--no-state, say): the preview's note says why only a copy can be.
      const copy: StartPhase = { phase: 'copy', command: line, folder, why: seen.note };
      this.issues.set(key, copy);
      return copy;
    }
    const hold = this.#holds.get(key);
    if (hold && this.#clock() < hold.until) {
      const held: StartPhase = { phase: 'held', until: hold.until, seconds: Math.ceil((hold.until - this.#clock()) / 1000), why: hold.why };
      this.issues.set(key, held);
      return held;
    }
    this.#sending.set(key, { req, line, folder });
    this.issues.delete(key);
    const era = this.#era;
    const a = await this.#client().start(req);
    this.#sending.delete(key);
    if (era !== this.#era) return null;
    const next = this.#phaseOf(a, req, folder, line);
    if (next.phase === 'held') this.#hold(key, next.until, next.seconds, next.why);
    if (next.phase === 'refused' && next.stale) this.#stale();
    this.issues.set(key, next);
    if (next.phase === 'unauthorized') this.#lost();
    return next;
  }

  // The hold ends when its wait is over: Open comes back, and the held words go (this hold's, not a later one's).
  #hold(key: string, until: number, seconds: number, why: StartHold): void {
    const hold = { until, why };
    this.#holds.set(key, hold);
    this.#after(seconds * 1000, () => {
      if (this.#holds.get(key) !== hold) return;
      this.#holds.delete(key);
      if (this.issues.get(key)?.phase === 'held') this.issues.delete(key);
    });
  }

  #phaseOf(a: StartAnswer, req: IssueStartRequest, folder: string, line: string): StartPhase {
    if (a.ok) {
      const { terminal, command, opened, note } = a.started;
      const differs = command !== line ? { differs: true as const } : {};
      // A start asked for a terminal answers copy too when that terminal made nothing; the note says why when known.
      if (terminal === 'copy' || opened === 'none') return { phase: 'copy', command, folder, why: note || (req.terminal === 'copy' ? '' : notReady(req.terminal)), ...differs };
      return { phase: 'started', terminal, tool: req.tool, number: req.number, command, folder, opened, note, ...differs };
    }
    switch (a.kind) {
      case 'held':
        return { phase: 'held', until: this.#clock() + a.seconds * 1000, seconds: a.seconds, why: a.why };
      case 'refused':
        return { phase: 'refused', message: a.message, stale: a.stale };
      case 'unauthorized':
        return { phase: 'unauthorized' };
      case 'late': {
        // Given up, not refused: the session may be open, so nothing is sent again by itself. (A copy start sends nothing.)
        const t = req.terminal as 'agterm' | 'tmux';
        return { phase: 'started', terminal: t, tool: req.tool, number: req.number, command: line, folder, opened: 'maybe', note: startLate(t) };
      }
      case 'failed':
        return { phase: 'failed', message: a.message };
    }
  }
}
