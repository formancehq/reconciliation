'use client';

/**
 * Ledger-connection seam.
 *
 * The rule builder can suggest ledger names. The reconciliation module no
 * longer serves them (GET /ledgers left v3.0.0 on 2026-12-04): a UI reads the
 * data ledgers through the Ledger API, with the user's own token, so it sees
 * only what that user may read. Until a console wires that client here, the
 * ledger field is free text.
 */

/** Best-effort ledger-name suggestion client. */
export interface LedgerNameClient {
  listLedgers(): Promise<{ name: string }[]>;
}

/** No suggestion client: the create dialogs keep the ledger field free text. */
export function useLedgerClient(): LedgerNameClient | null {
  return null;
}
