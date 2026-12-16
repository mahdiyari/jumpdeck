// Live terminals by tab key: sends input bytes to that terminal's session (used by broadcast input).
export const terms = new Map<string, (b: Uint8Array<ArrayBuffer>) => void>()
