<script lang="ts">
  // A Leftovers row's lines to copy and run in a terminal (data/leftovers.ts):
  // the remove command for a row in the safe class, otherwise why not and its
  // plain git lines, one Copy each. The page runs nothing. While the list
  // could not refresh (stale), the lines are not offered: they may be out of
  // date. Copy as in About: the clipboard, or else the line is selected.
  import { onMount } from 'svelte';
  import type { Leftover } from '../contract.gen';
  import { notSafeLine } from '../data/leftovers';

  let { it, stale }: { it: Leftover; stale: boolean } = $props();

  const COPY_MS = 2500;
  let codes = $state<HTMLElement[]>([]);
  let done = $state<{ at: number; how: 'copied' | 'selected' } | null>(null);
  let timer: ReturnType<typeof setTimeout> | undefined;
  onMount(() => () => clearTimeout(timer));

  const lines = $derived(it.removeCommand ? [it.removeCommand] : it.gitLines);
  const why = $derived(notSafeLine(it));

  async function copy(at: number) {
    clearTimeout(timer);
    try {
      if (!navigator.clipboard) throw new Error('no clipboard');
      await navigator.clipboard.writeText(lines[at]);
      done = { at, how: 'copied' };
    } catch {
      // Refused or unavailable: select the line so the keyboard can copy it.
      if (codes[at]) window.getSelection()?.selectAllChildren(codes[at]);
      done = { at, how: 'selected' };
    }
    timer = setTimeout(() => (done = null), COPY_MS);
  }

  const word = (at: number) => (done?.at !== at ? 'Copy' : done.how === 'copied' ? 'Copied' : 'Selected');
  const status = $derived(
    done?.how === 'copied' ? 'Copied to the clipboard' : done?.how === 'selected' ? 'Selected; copy it with your keyboard' : '',
  );
</script>

{#if !stale && (why || lines.length > 0)}
  <div class="lines">
    {#if why}<p class="why">{why}</p>{/if}
    {#each lines as line, i (i)}
      <div class="cmd">
        <code bind:this={codes[i]}>{line}</code>
        <button type="button" class="copy" class:copied={done?.at === i && done.how === 'copied'} onclick={() => void copy(i)}
          >{#if it.removeCommand}{done?.at === i ? word(i) : 'Copy remove command'}{:else}{word(i)}<span class="visually-hidden">{` line ${i + 1}`}</span>{/if}</button
        >
      </div>
    {/each}
    <span class="visually-hidden" role="status">{status}</span>
  </div>
{/if}

<style>
  .lines {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
  .why {
    margin: 0;
    font-size: var(--text-s);
    color: var(--muted);
  }
  .cmd {
    display: flex;
    border: 1px solid var(--border);
    background: var(--bg);
  }
  code {
    flex: 1;
    min-width: 0;
    padding: 6px 10px;
    font-family: var(--font-ui);
    font-size: var(--text-s);
    color: var(--fg);
    overflow-wrap: anywhere;
    white-space: pre-wrap; /* shown exactly as it is copied */
  }
  .copy {
    flex: none;
    min-width: 76px;
    min-height: 32px;
    padding: 0 12px;
    border-left: 1px solid var(--border);
    font-size: var(--text-xs);
    font-weight: 700;
    letter-spacing: 0.1em;
    text-transform: uppercase;
    text-align: center;
    color: var(--fg);
    transition:
      background-color var(--press) ease-out,
      color var(--press) ease-out;
  }
  .copy:hover {
    background: rgb(221 218 207 / 6%);
  }
  .copy.copied {
    color: var(--state-working);
  }
  .copy:focus-visible {
    outline-offset: -2px;
  }
  @media (max-width: 559px) {
    .cmd {
      flex-direction: column;
    }
    .copy {
      border-left: 0;
      border-top: 1px solid var(--border);
    }
  }
</style>
