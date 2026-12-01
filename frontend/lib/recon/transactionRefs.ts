/** A ledger transaction a resolution cites, by ID or by reference. */
export interface TransactionRef {
  ledger: string
  transactionID?: number
  reference?: string
}

/**
 * Parse the comma-separated references of the resolve form, in the notation
 * the API lists them back: `ledger#123` for a transaction ID, `ledger@ref` for
 * a transaction reference. Anything else is sent as typed, and the server
 * answers 400 with the reason.
 */
export function parseTransactionRefs(input: string): (TransactionRef | string)[] {
  return input
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean)
    .map((s) => {
      const byID = /^([^#@\s]+)#(\d+)$/.exec(s)
      if (byID) return { ledger: byID[1], transactionID: Number(byID[2]) }
      const byRef = /^([^#@\s]+)@(.+)$/.exec(s)
      if (byRef) return { ledger: byRef[1], reference: byRef[2] }
      return s
    })
}
