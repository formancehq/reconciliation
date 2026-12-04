'use client';

/**
 * A data ledger's indexed account-metadata keys (and value kind), so the rule
 * builder can offer a key picker with type-appropriate operators.
 *
 * The reconciliation module no longer serves them (GET
 * /ledgers/{ledger}/meta-fields left v3.0.0 on 2026-12-04): a UI reads the data
 * ledgers through the Ledger API, with the user's own token. Until a console
 * wires that read here, this yields no option and the builder falls back to a
 * free-text key.
 */
import type { AccountTypeView, MetaValueKind } from '@/lib/ledger-filter';

export interface MetaFieldOption {
  key: string;
  kind: MetaValueKind;
  /** Index build state; only 'ready' keys are actually queryable. */
  ready: boolean;
}

export interface LedgerFieldOptions {
  fields: MetaFieldOption[];
  accountTypes: AccountTypeView[];
  addressIndexed: boolean;
}

const EMPTY_OPTIONS: LedgerFieldOptions = { fields: [], accountTypes: [], addressIndexed: false };

export function useLedgerMetaFields(ledger: string): LedgerFieldOptions & { loading: boolean } {
  void ledger; // the seam keeps its signature for the Ledger API read
  return { ...EMPTY_OPTIONS, loading: false };
}
