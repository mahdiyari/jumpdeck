// Live terminals by pane key: sends input bytes to that terminal's session (used by synced input).
export const terms = new Map<string, (b: Uint8Array<ArrayBuffer>) => void>()
