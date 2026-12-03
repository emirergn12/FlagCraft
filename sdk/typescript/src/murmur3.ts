const C1_32 = 0xcc9e2d51;
const C2_32 = 0x1b873593;
const encoder = new TextEncoder();

function rotl32(x: number, r: number): number {
  return ((x << r) | (x >>> (32 - r))) >>> 0;
}

/**
 * Pure TypeScript 32-bit MurmurHash3 matching FlagCraft's Go evaluator bit-for-bit.
 */
export function murmur3_32(input: string, seed = 0): number {
  const data = encoder.encode(input);
  let h = seed >>> 0;
  const nblocks = Math.floor(data.length / 4);

  for (let i = 0; i < nblocks; i++) {
    const idx = i * 4;
    let k =
      (data[idx] |
        (data[idx + 1] << 8) |
        (data[idx + 2] << 16) |
        (data[idx + 3] << 24)) >>>
      0;

    k = Math.imul(k, C1_32) >>> 0;
    k = rotl32(k, 15);
    k = Math.imul(k, C2_32) >>> 0;

    h = (h ^ k) >>> 0;
    h = rotl32(h, 13);
    h = (Math.imul(h, 5) + 0xe6546b64) >>> 0;
  }

  const tailIdx = nblocks * 4;
  let k1 = 0;

  switch (data.length & 3) {
    case 3:
      k1 ^= data[tailIdx + 2] << 16;
    // falls through
    case 2:
      k1 ^= data[tailIdx + 1] << 8;
    // falls through
    case 1:
      k1 ^= data[tailIdx];
      k1 = Math.imul(k1, C1_32) >>> 0;
      k1 = rotl32(k1, 15);
      k1 = Math.imul(k1, C2_32) >>> 0;
      h = (h ^ k1) >>> 0;
  }

  // Finalization mix
  h = (h ^ data.length) >>> 0;
  h = (h ^ (h >>> 16)) >>> 0;
  h = Math.imul(h, 0x85ebca6b) >>> 0;
  h = (h ^ (h >>> 13)) >>> 0;
  h = Math.imul(h, 0xc2b2ae35) >>> 0;
  h = (h ^ (h >>> 16)) >>> 0;

  return h >>> 0;
}

/**
 * Computes a deterministic rollout bucket in [0.0, 100.0) identical to the Go engine.
 */
export function computeBucket(flagKey: string, targetKey: string): number {
  const hashVal = murmur3_32(`${flagKey}:${targetKey}`, 0);
  return (hashVal % 10000) / 100.0;
}

export function isInRollout(
  flagKey: string,
  targetKey: string,
  percentage: number
): boolean {
  if (percentage <= 0) return false;
  if (percentage >= 100) return true;
  return computeBucket(flagKey, targetKey) < percentage;
}
