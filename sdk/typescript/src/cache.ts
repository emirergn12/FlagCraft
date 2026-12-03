import { Flag } from "./types";

/**
 * Offline-first local in-memory cache storing synced & bootstrapped feature flags.
 */
export class LocalFlagCache {
  private readonly flags = new Map<string, Flag>();
  private lastSyncedAt: Date | null = null;

  constructor(bootstrapFlags?: Flag[]) {
    if (bootstrapFlags?.length) {
      this.replaceAll(bootstrapFlags, false);
    }
  }

  get(key: string): Flag | undefined {
    return this.flags.get(key);
  }

  has(key: string): boolean {
    return this.flags.has(key);
  }

  set(flag: Flag): void {
    this.flags.set(flag.key, flag);
    this.lastSyncedAt = new Date();
  }

  delete(key: string): boolean {
    const removed = this.flags.delete(key);
    if (removed) {
      this.lastSyncedAt = new Date();
    }
    return removed;
  }

  replaceAll(flags: Flag[], markSynced = true): void {
    this.flags.clear();
    for (const flag of flags) {
      this.flags.set(flag.key, flag);
    }
    if (markSynced) {
      this.lastSyncedAt = new Date();
    }
  }

  getAll(): Flag[] {
    return Array.from(this.flags.values());
  }

  size(): number {
    return this.flags.size;
  }

  getLastSyncedAt(): Date | null {
    return this.lastSyncedAt;
  }

  /** Exports cache contents as a JSON snapshot for offline persistence */
  exportSnapshot(): string {
    return JSON.stringify(this.getAll());
  }

  /** Hydrates cache from an offline JSON snapshot */
  importSnapshot(snapshotJson: string): void {
    const parsed = JSON.parse(snapshotJson) as Flag[];
    if (Array.isArray(parsed)) {
      this.replaceAll(parsed, false);
    }
  }
}
