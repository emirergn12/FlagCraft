import { LocalFlagCache } from "./cache";
import { evaluateFlag } from "./evaluator";
import { SSEFrame, SSEStreamListener } from "./sse";
import {
  EvaluationContext,
  EvaluationResult,
  Flag,
  FlagCraftConfig,
  FlagEvent,
} from "./types";

type FlagChangeListener = (event: FlagEvent) => void;

/**
 * Offline-first FlagCraft client with in-memory caching, local MurmurHash3 evaluation,
 * and automatic real-time SSE synchronization.
 */
export class FlagCraftClient {
  private readonly config: FlagCraftConfig;
  private readonly cache: LocalFlagCache;
  private readonly fetchFn: typeof fetch;
  private readonly listeners = new Set<FlagChangeListener>();
  private sseListener: SSEStreamListener | null = null;
  private ready = false;
  private connected = false;
  private readyResolvers: Array<() => void> = [];

  constructor(config: FlagCraftConfig) {
    this.config = config;
    this.cache = new LocalFlagCache(config.bootstrapFlags);
    this.fetchFn = config.fetchFn ?? globalThis.fetch.bind(globalThis);

    if (config.bootstrapFlags?.length) {
      this.ready = true;
    }
  }

  /**
   * Starts real-time SSE synchronization (if enabled) and waits briefly for initial sync.
   * Never throws if the server is offline — falls back gracefully to local cache/defaults.
   */
  async init(waitTimeoutMs = 3000): Promise<void> {
    if (this.config.streaming !== false) {
      this.startStreaming();
      await this.waitForReady(waitTimeoutMs);
    } else {
      await this.refresh();
    }
  }

  /**
   * Starts the background SSE connection to `/api/v1/stream`.
   */
  startStreaming(): void {
    if (this.sseListener) return;

    const base = this.config.baseUrl.replace(/\/+$/, "");
    const params = new URLSearchParams({
      tenant_id: this.config.tenantId,
      env: this.config.environmentId,
    });
    const streamUrl = `${base}/api/v1/stream?${params.toString()}`;

    const headers: Record<string, string> = {};
    if (this.config.apiKey) {
      headers["X-API-Key"] = this.config.apiKey;
    }

    this.sseListener = new SSEStreamListener({
      url: streamUrl,
      headers,
      fetchFn: this.fetchFn,
      reconnectBaseDelayMs: this.config.reconnectBaseDelayMs,
      reconnectMaxDelayMs: this.config.reconnectMaxDelayMs,
      onConnect: () => {
        this.connected = true;
      },
      onDisconnect: (err) => {
        this.connected = false;
        if (err) {
          this.config.onError?.(err);
        }
      },
      onEvent: (frame) => this.handleSSEFrame(frame),
    });

    this.sseListener.start();
  }

  /**
   * Fetches all flags over REST (`GET /api/v1/flags`) and updates the local cache.
   * Safe in offline scenarios: logs error via `onError` and keeps existing cached flags.
   */
  async refresh(): Promise<boolean> {
    try {
      const base = this.config.baseUrl.replace(/\/+$/, "");
      const params = new URLSearchParams({
        tenant_id: this.config.tenantId,
        env: this.config.environmentId,
      });
      const headers: Record<string, string> = {};
      if (this.config.apiKey) {
        headers["X-API-Key"] = this.config.apiKey;
      }

      const res = await this.fetchFn(`${base}/api/v1/flags?${params.toString()}`, {
        method: "GET",
        headers,
      });
      if (!res.ok) {
        throw new Error(`FlagCraft refresh failed with HTTP ${res.status}`);
      }
      const data = (await res.json()) as { flags?: Flag[] };
      if (Array.isArray(data.flags)) {
        this.cache.replaceAll(data.flags);
        this.markReady();
      }
      return true;
    } catch (err) {
      this.config.onError?.(err instanceof Error ? err : new Error(String(err)));
      return false;
    }
  }

  /**
   * Evaluates a boolean feature flag locally in microseconds from in-memory cache.
   * Offline-first: never blocks on network calls and returns `defaultValue` if absent.
   */
  isFeatureEnabled(
    flagKey: string,
    context: EvaluationContext = {},
    defaultValue?: boolean
  ): boolean {
    const fallback =
      defaultValue ??
      Boolean(this.config.defaultValues?.[flagKey] ?? false);

    const flag = this.cache.get(flagKey);
    if (!flag) {
      return fallback;
    }

    const result = evaluateFlag(flag, context, fallback);
    return result.enabled;
  }

  /**
   * Evaluates any flag type (BOOLEAN, STRING, NUMBER, JSON) and returns its typed value.
   */
  getVariation<T = unknown>(
    flagKey: string,
    context: EvaluationContext = {},
    defaultValue?: T
  ): T {
    const fallback =
      defaultValue ??
      (this.config.defaultValues?.[flagKey] as T | undefined);

    const flag = this.cache.get(flagKey);
    if (!flag) {
      return fallback as T;
    }

    const result = evaluateFlag(flag, context, fallback);
    return (result.value as T) ?? (fallback as T);
  }

  /**
   * Returns full evaluation details including matched rule ID and reason.
   */
  evaluate(
    flagKey: string,
    context: EvaluationContext = {},
    defaultValue: unknown = false
  ): EvaluationResult {
    const fallback =
      this.config.defaultValues?.[flagKey] ?? defaultValue;
    const flag = this.cache.get(flagKey);
    const result = evaluateFlag(flag, context, fallback);
    if (!result.flagKey) {
      result.flagKey = flagKey;
    }
    return result;
  }

  /**
   * Registers a callback invoked on every real-time SSE flag update or auto-rollback.
   * Returns an unsubscribe function.
   */
  onFlagChange(listener: FlagChangeListener): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  /** Returns a read-only view of the current local cache */
  getCachedFlags(): Flag[] {
    return this.cache.getAll();
  }

  exportOfflineSnapshot(): string {
    return this.cache.exportSnapshot();
  }

  importOfflineSnapshot(snapshotJson: string): void {
    this.cache.importSnapshot(snapshotJson);
    this.markReady();
  }

  isReady(): boolean {
    return this.ready;
  }

  isConnected(): boolean {
    return this.connected;
  }

  /** Gracefully closes the SSE connection and clears listeners */
  close(): void {
    if (this.sseListener) {
      this.sseListener.stop();
      this.sseListener = null;
    }
    this.connected = false;
    this.listeners.clear();
  }

  private waitForReady(timeoutMs: number): Promise<void> {
    if (this.ready || timeoutMs <= 0) {
      return Promise.resolve();
    }

    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        resolve();
      }, timeoutMs);

      this.readyResolvers.push(() => {
        clearTimeout(timer);
        resolve();
      });
    });
  }

  private markReady(): void {
    this.ready = true;
    const resolvers = this.readyResolvers.splice(0, this.readyResolvers.length);
    for (const resolve of resolvers) {
      resolve();
    }
  }

  private handleSSEFrame(frame: SSEFrame): void {
    try {
      const payload = JSON.parse(frame.data) as FlagEvent;

      if (frame.event === "sync" || payload.type === "INITIAL_SYNC") {
        if (Array.isArray(payload.flags)) {
          this.cache.replaceAll(payload.flags);
        }
        this.markReady();
        this.notifyListeners(payload);
        return;
      }

      if (frame.event === "flag_update") {
        if (payload.type === "FLAG_DELETED" && payload.flag_key) {
          this.cache.delete(payload.flag_key);
        } else if (payload.flag) {
          this.cache.set(payload.flag);
        }
        this.notifyListeners(payload);
      }
    } catch (err) {
      this.config.onError?.(err instanceof Error ? err : new Error(String(err)));
    }
  }

  private notifyListeners(event: FlagEvent): void {
    for (const listener of this.listeners) {
      try {
        listener(event);
      } catch {
        // Isolate user callback errors from SDK stream loop
      }
    }
  }
}
