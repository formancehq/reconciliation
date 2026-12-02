const ACTOR_KEY = "recon.operator"

interface ActorStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

function browserSessionStorage(): ActorStorage | null {
  if (typeof window === "undefined") return null
  try {
    return window.sessionStorage
  } catch {
    return null
  }
}

/**
 * The actor remembered for this tab, to prefill the `by` field of alert
 * actions. The standalone app has no signed-in user, so the operator types it.
 */
export function resolveReconActor(
  storage: ActorStorage | null = browserSessionStorage()
): string {
  try {
    return storage?.getItem(ACTOR_KEY)?.trim() || ""
  } catch {
    return ""
  }
}

/** Remember a manually entered fallback for this tab only. */
export function rememberReconActor(
  actor: string,
  storage: ActorStorage | null = browserSessionStorage()
): void {
  if (!storage) return
  const normalized = actor.trim()
  try {
    if (normalized) storage.setItem(ACTOR_KEY, normalized)
    else storage.removeItem(ACTOR_KEY)
  } catch {
    /* ignore unavailable tab storage */
  }
}
