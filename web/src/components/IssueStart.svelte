<script lang="ts">
  // Starting an agent on an issue (#34), under the issue's row in the Issues
  // panel: the choices (folder when the repository has several clones on the
  // board, tool, mode, worktree) with the command the server would type, then
  // the result. sitboard opens a NEW terminal session that shows the command
  // and runs it only on the owner's Enter there; it types nothing. With no
  // terminal it shows the command to copy. The command shown is always the
  // server's own line.
  import { onMount } from 'svelte';
  import type { Project, RepoIssues, StartMode, StartTool } from '../contract.gen';
  import { modesOf, reconcile, startKey, startRequest, withTool, type StartChoice } from '../data/start';
  import { phaseLine, type StartState } from '../data/start.svelte';
  import { exact } from '../data/text';
  import {
    modeName,
    NO_START_TOOL,
    NO_TERMINAL,
    noTerminalText,
    START_DIFFERS_COPY,
    START_DIFFERS_OPEN,
    startHeld,
    START_UNAUTHORIZED,
    startAfter,
    startButton,
    startOpened,
    startPreview,
    startWaits,
    toolName,
    worktreeLabel,
  } from '../data/words';

  let {
    id,
    st,
    repo,
    number,
    folders,
    offer,
    onclose,
  }: {
    id: string;
    st: StartState;
    repo: RepoIssues;
    number: number;
    /** The board's projects that are checkouts of the repository, in board order. */
    folders: readonly Project[];
    /** A new start is offered (the row is listed with no agent seen); without it only the result shows. */
    offer: boolean;
    onclose: () => void;
  } = $props();

  const key = $derived(startKey(repo.key, number));
  const phase = $derived(st.phase(key));
  // The choice: while a start is out, the one sent; else the owner's (kept in the store, so a
  // row that moves keeps it) against the folders and options there are now, or the defaults.
  const choice = $derived.by((): StartChoice | null => {
    if (phase?.phase === 'sending') {
      const { projectId, tool, mode, worktree, terminal } = phase.req;
      return { projectId, tool, mode, worktree, terminal };
    }
    return st.options ? reconcile(st.draft(key) ?? null, st.options, folders) : null;
  });
  const folder = $derived(folders.find((f) => f.id === choice?.projectId));
  const req = $derived(choice ? startRequest(repo, number, choice) : null);
  const command = $derived(req ? st.previewOf(req) : undefined);
  const previewFailed = $derived(req ? st.previewFailed(req) : undefined);
  // While a start is out the choices are locked, so the line approved at the click stays shown.
  const sending = $derived(phase?.phase === 'sending');
  const holdNow = $derived(st.holdNow(key));
  let copied = $state(false);
  let result = $state<HTMLElement>();

  onMount(() => {
    void st.loadOptions();
  });

  // A choice the board or the options forced (the folder or tool chosen is gone, or the default one) is kept
  // as the choice, and its command is asked afresh: Open waits for that answer.
  const same = (a: StartChoice, b: StartChoice) => a.projectId === b.projectId && a.tool === b.tool && a.mode === b.mode && a.worktree === b.worktree;
  let last: StartChoice | null = null; // the choice shown before; not reactive
  $effect(() => {
    const c = choice;
    if (!c || !req || sending) return;
    const made = st.draft(key);
    const forced = made ? !same(made, c) : last !== null && !same(last, c);
    last = c;
    if (forced) st.fallBack(key, c, req);
  });

  $effect(() => {
    if (req) void st.preview(req); // no folder offered (offer false): no choice, no preview
  });

  // A result takes the place of the form: focus goes to it, so it is read and Close is next.
  $effect(() => {
    if (result) result.focus();
  });

  function pick(c: Partial<StartChoice>) {
    if (choice) st.setDraft(key, { ...choice, ...c });
  }
  function pickTool(t: StartTool) {
    if (choice && st.options) st.setDraft(key, withTool(choice, st.options, t));
  }
  async function send() {
    if (!req || !folder || sending) return; // st.start sends only a previewed choice
    copied = false;
    await st.start(key, req, folder.path); // a stale refusal reads the list and the options again
  }
  function close() {
    if (sending) return; // a start that is out cannot be closed: its answer comes under the row
    st.dismiss(key);
    onclose();
  }
  // Listened to on the block itself, before it reaches the panel's own Escape.
  let root = $state<HTMLElement>();
  $effect(() => {
    const el = root;
    if (!el) return;
    el.addEventListener('keydown', onkeydown);
    return () => el.removeEventListener('keydown', onkeydown);
  });
  function onkeydown(e: KeyboardEvent) {
    if (e.key !== 'Escape') return;
    e.preventDefault();
    e.stopPropagation();
    close();
  }
  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text);
      copied = true;
    } catch {
      // No clipboard (an insecure page, a refusal): the command stays shown to select by hand.
      copied = false;
    }
  }
  const MODES: StartMode[] = ['default', 'plan'];
</script>

<!-- Escape in here closes the choices or the result, never the panel (nothing while a start is out: it cannot close then). -->
<div class="start" {id} bind:this={root}>
  {#if phase?.phase === 'started'}
    <div class="done" class:maybe={phase.opened === 'maybe'} tabindex="-1" bind:this={result} role="status">
      <p><strong>{startOpened(phase.terminal, phase.opened)}</strong> {startWaits(phase.tool, phase.opened)}</p>
      {#if phase.differs}<p class="warn" role="alert">{START_DIFFERS_OPEN}</p>{/if}
      {#if phase.note}<p class="note">{phase.note}</p>{/if}
      <code class="cmd">{phase.command}</code>
      <span class="hint">{startAfter(exact(phase.folder), phase.number)}</span>
      <span class="acts"><button type="button" class="btn quiet" onclick={close}>Close</button></span>
    </div>
  {:else if phase?.phase === 'copy'}
    <div class="copy" tabindex="-1" bind:this={result} role="status">
      <p><strong>{NO_TERMINAL}</strong>{noTerminalText(phase.why, exact(phase.folder))}</p>
      {#if phase.differs}<p class="warn" role="alert">{START_DIFFERS_COPY}</p>{/if}
      <code class="cmd">{phase.command}</code>
      <span class="acts">
        {#if !phase.differs}
          <button type="button" class="btn primary" onclick={() => copy(phase.command)}>{copied ? 'Copied' : 'Copy command'}</button>
        {/if}
        <button type="button" class="btn quiet" onclick={close}>Close</button>
      </span>
    </div>
  {:else if !offer}
    <!-- The row no longer offers a start (an agent is seen on it now): what came of the last one, and Close. -->
    <div class="form" aria-busy={sending}>
      {#if phase?.phase === 'sending'}
        <p class="hint">Opening…</p>
        <code class="cmd">{phase.line}</code>
      {:else if phase}
        <p class="warn" role="alert">{phaseLine(phase)}</p>
      {/if}
      <span class="acts"><button type="button" class="btn quiet" disabled={sending} onclick={close}>Close</button></span>
    </div>
  {:else}
    <div class="form" aria-busy={sending || st.optionsStatus === 'loading'}>
      {#if !st.options}
        {#if st.optionsStatus === 'failed'}
          <p class="warn" role="alert">{st.optionsError}</p>
        {:else if st.optionsStatus === 'unauthorized'}
          <p class="warn" role="alert">{START_UNAUTHORIZED}</p>
        {:else}
          <p class="hint">Reading what can start…</p>
        {/if}
      {:else if !choice}
        <p class="hint">{NO_START_TOOL}</p>
      {:else}
        {#if folders.length > 1}
          <div class="fr" role="group" aria-label="Folder">
            <span class="fl" aria-hidden="true">Folder</span>
            <span class="chips">
              {#each folders as f (f.id)}
                <button type="button" class="chip" aria-pressed={choice.projectId === f.id} disabled={sending} title={exact(f.path)} onclick={() => pick({ projectId: f.id })}>{exact(f.name)}</button>
              {/each}
            </span>
          </div>
        {/if}
        <div class="fr" role="group" aria-label="Tool">
          <span class="fl" aria-hidden="true">Tool</span>
          <span class="chips">
            {#each st.options.tools as t (t.tool)}
              <button type="button" class="chip" aria-pressed={choice.tool === t.tool} disabled={sending} onclick={() => pickTool(t.tool)}>{toolName(t.tool)}</button>
            {/each}
          </span>
        </div>
        <div class="fr" role="group" aria-label="Mode">
          <span class="fl" aria-hidden="true">Mode</span>
          <span class="chips">
            {#each MODES as m (m)}
              <button
                type="button"
                class="chip"
                aria-pressed={choice.mode === m}
                disabled={sending || !modesOf(st.options, choice.tool).includes(m)}
                onclick={() => pick({ mode: m })}>{modeName(m)}</button
              >
            {/each}
          </span>
        </div>
        <div class="fr">
          <span class="fl" aria-hidden="true">Worktree</span>
          <label class="check">
            <input type="checkbox" disabled={sending} checked={choice.worktree} onchange={(e) => pick({ worktree: e.currentTarget.checked })} />
            {worktreeLabel(choice.tool, number)}
          </label>
        </div>
        {#if phase?.phase === 'sending'}
          <!-- What was sent, as approved at the click, whatever the board says meanwhile. -->
          <span class="hint">{startPreview(phase.req.terminal, exact(phase.folder))}</span>
          <code class="cmd">{phase.line}</code>
        {:else if folder}
          <span class="hint">{startPreview(choice.terminal, exact(folder.path))}</span>
          {#if previewFailed}
            <!-- A refused preview is said once, as the issue's refusal below. -->
            {#if !(phase?.phase === 'refused' && phase.preview)}<p class="warn" role="alert">{previewFailed}</p>{/if}
            <span class="acts"><button type="button" class="btn quiet" onclick={() => req && void st.retryPreview(req)}>Try again</button></span>
          {:else}
            <code class="cmd" aria-busy={!command}>{command ?? '…'}</code>
          {/if}
        {/if}
      {/if}
      <!-- What came of the last start, whether or not a new choice can be offered now (no tool left, say). -->
      {#if phase?.phase === 'held'}
        <p class="warn" role="alert">{startHeld(phase.why, phase.seconds)}</p>
      {:else if phase?.phase === 'refused' || phase?.phase === 'failed'}
        <p class="warn" role="alert">{phase.message}</p>
      {:else if phase?.phase === 'unauthorized'}
        <p class="warn" role="alert">{START_UNAUTHORIZED}</p>
      {:else if holdNow}
        <!-- The held words were closed, the hold was not: why Open is off, and for how long now. -->
        <p class="warn" role="alert">{startHeld(holdNow.why, holdNow.seconds)}</p>
      {/if}
      <span class="acts">
        {#if choice}
          <button type="button" class="btn primary" disabled={sending || st.held(key) || !folder || !command} onclick={send}>{startButton(choice.terminal)}</button>
        {/if}
        <button type="button" class="btn quiet" disabled={sending} onclick={close}>Cancel</button>
      </span>
    </div>
  {/if}
</div>

<style>
  .start {
    grid-column: 1 / -1;
    margin: 6px 0 2px;
  }
  .form,
  .done,
  .copy {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 10px 12px 12px;
    border: 1px solid var(--border);
    border-left: 2px solid var(--amber-line);
  }
  .form {
    background: rgb(221 218 207 / 2%);
  }
  .done {
    gap: 6px;
    border-color: var(--working-edge);
    border-left-color: var(--state-working);
    background: var(--working-soft);
  }
  .copy {
    gap: 6px;
  }
  /* A session that may be open is not a sure start: amber, as the copy block. */
  .done.maybe {
    border-color: var(--border);
    border-left-color: var(--amber-line);
    background: none;
  }
  .done.maybe strong {
    color: var(--amber);
  }
  .done:focus,
  .copy:focus {
    outline: none;
  }
  .done:focus-visible,
  .copy:focus-visible {
    outline: 2px solid var(--amber-line);
    outline-offset: 2px;
  }
  /* A folder or a note can be one long unbroken word: it wraps rather than make a phone's panel scroll sideways.
     Folders are shown exactly (exact()), as the Leftovers sheet shows paths: every space kept. */
  p,
  .hint {
    margin: 0;
    overflow-wrap: anywhere;
    white-space: pre-wrap;
  }
  p {
    color: var(--fg);
  }
  .done strong {
    color: var(--state-working);
    font-weight: 700;
  }
  .note {
    color: var(--fg-body);
    font-size: var(--text-xs);
  }
  .copy strong {
    color: var(--amber);
    font-weight: 700;
  }
  .fr {
    display: grid;
    grid-template-columns: 10ch minmax(0, 1fr);
    gap: 6px;
    align-items: baseline;
  }
  .fl {
    color: var(--muted);
    font-size: var(--text-xs);
    letter-spacing: var(--label-tracking);
    text-transform: uppercase;
  }
  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .chip {
    display: inline-flex;
    align-items: center;
    min-height: 32px;
    max-width: 100%;
    padding: 0 10px;
    border: 1px solid var(--border);
    color: var(--fg-body);
    font-size: var(--text-xs);
    letter-spacing: 0.06em;
    overflow-wrap: anywhere;
    white-space: pre-wrap;
  }
  .chip:hover:not(:disabled) {
    color: var(--fg);
    background: rgb(221 218 207 / 5%);
  }
  .chip[aria-pressed='true'] {
    border-color: var(--amber);
    color: var(--amber);
  }
  .chip:disabled {
    opacity: 0.45;
    cursor: default;
  }
  .check {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    min-height: 32px;
    color: var(--fg-body);
    font-size: var(--text-xs);
    cursor: pointer;
  }
  .check input {
    width: 14px;
    height: 14px;
    margin: 0;
    accent-color: var(--amber);
  }
  .cmd {
    display: block;
    padding: 6px 8px;
    border: 1px solid var(--rule-strong);
    background: var(--bg);
    color: var(--fg);
    font-family: var(--font-ui);
    font-size: var(--text-xs);
    font-variant-ligatures: none;
    overflow-wrap: anywhere;
    white-space: pre-wrap;
    user-select: all;
  }
  .hint {
    color: var(--muted);
    font-size: var(--text-xs);
  }
  .warn {
    color: var(--state-failing);
  }
  .acts {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: center;
  }
  .btn {
    display: inline-flex;
    align-items: center;
    min-height: 32px;
    padding: 0 10px;
    border: 1px solid var(--border);
    color: var(--fg);
    font-size: var(--text-xs);
    font-weight: 700;
    letter-spacing: 0.1em;
    text-transform: uppercase;
    white-space: nowrap;
  }
  .btn:hover:not(:disabled) {
    background: rgb(221 218 207 / 5%);
  }
  .btn.primary {
    border-color: var(--amber);
    color: var(--amber);
    background: var(--amber-soft);
  }
  .btn.primary:hover:not(:disabled) {
    color: var(--amber-hover);
  }
  .btn.quiet {
    font-weight: 400;
    color: var(--fg-body);
  }
  .btn:disabled {
    opacity: 0.45;
    cursor: default;
  }
</style>
