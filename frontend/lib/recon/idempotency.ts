/**
 * Idempotency keys for the eight writes (RFC 0022): create, patch and evaluate
 * a rule, and the five alert actions. The server records each key with the
 * write itself: the same key with the same request is replayed, never run
 * twice, and the same key with another request answers 409
 * IDEMPOTENCY_KEY_REUSED.
 */

/** A fresh key: an opaque UUID, within the server's 1 to 256 visible ASCII characters. */
export function newIdempotencyKey(): string {
  return globalThis.crypto.randomUUID()
}

/**
 * One key per distinct request. Sending the same request again (a retry after
 * a lost response or a network error) reuses its key, so the server replays the
 * first outcome; a changed request (another note, another version) gets a new
 * key. Keep one instance per form, for as long as the form is open.
 */
export class IdempotencyKeys {
  private readonly keys = new Map<string, string>()

  keyFor(request: unknown): string {
    const identity = JSON.stringify(request)
    let key = this.keys.get(identity)
    if (!key) {
      key = newIdempotencyKey()
      this.keys.set(identity, key)
    }
    return key
  }
}
