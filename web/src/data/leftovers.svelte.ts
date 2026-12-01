// The sheet's leftovers state: loaded when the sheet opens and again every
// minute while it is open. A lost key clears the list at once. The last list
// that loaded is kept while a later load fails.

import type { Leftover, Leftovers } from '../contract.gen';
import { generationOf, type LeftoversClient } from './leftovers';

export type LeftoversStatus = 'loading' | 'ready' | 'failed' | 'unauthorized';

/** How often the list is loaded again while the sheet is open. */
export const LEFTOVERS_REFRESH = 60_000;

export class LeftoversState {
  status = $state<LeftoversStatus>('loading');
  data = $state<Leftovers | null>(null);
  error = $state('');

  #client: () => LeftoversClient;
  #generations: () => Record<string, string>;
  #seq = 0;
  #out = 0; // requests still out
  #stopped = false;

  /** generations: the latest snapshot's gitlabGenerations. */
  constructor(client: () => LeftoversClient, generations: () => Record<string, string> = () => ({})) {
    this.#client = client;
    this.#generations = generations;
  }

  /**
   * A GitLab row shows only while the list's generation for its site equals
   * the latest snapshot's. A site the list holds under another login (its
   * generation differs, older or newer, or the snapshot has none) shows
   * none of its rows, and the list may be incomplete: what that login said
   * is not shown, rows and "nothing there" alike. Other sites stay.
   */
  #current(l: Leftovers): Leftovers {
    if (l.state !== 'ready') return l;
    const now = this.#generations();
    const stale = Object.keys(l.gitlabGenerations).some((site) => generationOf(now, site) !== l.gitlabGenerations[site]);
    const items = l.items.filter((it) => {
      if (it.pullRequest.forge !== 'gitlab') return true;
      const g = generationOf(l.gitlabGenerations, it.pullRequest.host);
      return g !== undefined && g === generationOf(now, it.pullRequest.host);
    });
    if (!stale && items.length === l.items.length) return l;
    // Held counts are summed across sites: a stale site's share cannot be
    // told apart, so none shows until a current answer (#188 final check: 6).
    return { ...l, items, held: stale ? [] : l.held, partial: true };
  }

  /** Loads now and every LEFTOVERS_REFRESH; returns a stop function. */
  start(every = LEFTOVERS_REFRESH): () => void {
    void this.refresh();
    const timer = setInterval(() => void this.refresh(), every);
    return () => {
      clearInterval(timer);
      this.#stopped = true;
      this.#seq++; // an answer still out is dropped
    };
  }

  /**
   * Only the answer to the latest request is kept, except a lost key: that
   * answer to any request clears the list and drops the others still out.
   */
  async refresh(): Promise<void> {
    if (this.status === 'unauthorized') return;
    const seq = ++this.#seq;
    if (!this.data) this.status = 'loading';
    this.#out++;
    const r = await this.#client().load().finally(() => this.#out--);
    if (!r.ok && r.kind === 'unauthorized') {
      if (this.#stopped) return;
      this.#seq++;
      this.status = 'unauthorized';
      this.data = null; // private paths go with the key
      return;
    }
    if (seq !== this.#seq) return;
    if (r.ok) {
      this.data = this.#current(r.leftovers);
      this.status = 'ready';
      this.error = '';
    } else {
      this.status = 'failed';
      this.error = r.message;
    }
  }

  /**
   * Drops the rows keep refuses from the list kept (a GitLab host whose
   * login went), for good: a later failed load shows the list as it was,
   * without them. An answer still out may have been made before; it is
   * dropped and the list loaded again.
   */
  forget(keep: (it: Leftover) => boolean): void {
    if (this.data?.state === 'ready' && !this.data.items.every(keep)) {
      // What that login said is gone: the list may be incomplete.
      this.data = { ...this.data, items: this.data.items.filter(keep), partial: true };
    }
    if (this.#out > 0 && !this.#stopped && this.status !== 'unauthorized') {
      void this.refresh(); // a newer request: the one out is dropped
    }
  }

  /**
   * A site's generation in the snapshot moved or went (a GitLab login
   * sitboard asked under there is not the one it asks under now): that
   * site's rows kept go for good, rows and "nothing there" alike, so the list
   * may be incomplete, also when a later load fails. An answer still out is
   * dropped, and the list is loaded again at once.
   */
  revoked(): void {
    if (this.data?.state === 'ready') {
      this.data = this.#current(this.data);
    }
    if (!this.#stopped && this.status !== 'unauthorized') void this.refresh();
  }
}
