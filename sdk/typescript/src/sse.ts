export interface SSEFrame {
  event: string;
  data: string;
}

export interface SSEListenerOptions {
  url: string;
  headers?: Record<string, string>;
  fetchFn?: typeof fetch;
  reconnectBaseDelayMs?: number;
  reconnectMaxDelayMs?: number;
  onEvent: (frame: SSEFrame) => void;
  onConnect?: () => void;
  onDisconnect?: (err?: Error) => void;
}

/**
 * Lightweight, zero-dependency fetch-based SSE stream listener with automatic exponential backoff reconnect.
 * Works identically in Node.js (>=18) and modern browsers.
 */
export class SSEStreamListener {
  private readonly url: string;
  private readonly headers: Record<string, string>;
  private readonly fetchFn: typeof fetch;
  private readonly baseDelay: number;
  private readonly maxDelay: number;
  private readonly onEvent: (frame: SSEFrame) => void;
  private readonly onConnect?: () => void;
  private readonly onDisconnect?: (err?: Error) => void;

  private abortController: AbortController | null = null;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private stopped = true;
  private attempt = 0;

  constructor(options: SSEListenerOptions) {
    this.url = options.url;
    this.headers = options.headers ?? {};
    this.fetchFn = options.fetchFn ?? globalThis.fetch.bind(globalThis);
    this.baseDelay = options.reconnectBaseDelayMs ?? 1000;
    this.maxDelay = options.reconnectMaxDelayMs ?? 30000;
    this.onEvent = options.onEvent;
    this.onConnect = options.onConnect;
    this.onDisconnect = options.onDisconnect;
  }

  start(): void {
    if (!this.stopped) return;
    this.stopped = false;
    this.attempt = 0;
    void this.connectLoop();
  }

  stop(): void {
    this.stopped = true;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.abortController) {
      this.abortController.abort();
      this.abortController = null;
    }
  }

  private async connectLoop(): Promise<void> {
    if (this.stopped) return;

    this.abortController = new AbortController();
    try {
      const response = await this.fetchFn(this.url, {
        method: "GET",
        headers: {
          Accept: "text/event-stream",
          "Cache-Control": "no-cache",
          ...this.headers,
        },
        signal: this.abortController.signal,
      });

      if (!response.ok || !response.body) {
        throw new Error(`SSE stream failed with HTTP ${response.status}`);
      }

      this.attempt = 0;
      this.onConnect?.();

      await this.readStream(response.body);
      if (!this.stopped) {
        this.onDisconnect?.();
        this.scheduleReconnect();
      }
    } catch (err) {
      if (this.stopped) return;
      const error = err instanceof Error ? err : new Error(String(err));
      if (error.name === "AbortError") return;
      this.onDisconnect?.(error);
      this.scheduleReconnect();
    }
  }

  private async readStream(body: ReadableStream<Uint8Array>): Promise<void> {
    const reader = body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";

    try {
      while (!this.stopped) {
        const { done, value } = await reader.read();
        if (done) break;

        buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, "\n");

        let boundary = buffer.indexOf("\n\n");
        while (boundary !== -1) {
          const rawBlock = buffer.slice(0, boundary);
          buffer = buffer.slice(boundary + 2);
          this.parseBlock(rawBlock);
          boundary = buffer.indexOf("\n\n");
        }
      }
    } finally {
      reader.releaseLock();
    }
  }

  private parseBlock(rawBlock: string): void {
    const lines = rawBlock.split("\n");
    let eventName = "message";
    const dataLines: string[] = [];

    for (const line of lines) {
      if (!line || line.startsWith(":")) {
        // Ignore empty lines and SSE heartbeat comments (`: ping`)
        continue;
      }
      if (line.startsWith("event:")) {
        eventName = line.slice(6).trim();
      } else if (line.startsWith("data:")) {
        dataLines.push(line.slice(5).trimStart());
      }
    }

    if (dataLines.length > 0) {
      this.onEvent({
        event: eventName,
        data: dataLines.join("\n"),
      });
    }
  }

  private scheduleReconnect(): void {
    if (this.stopped) return;
    const delay = Math.min(this.baseDelay * Math.pow(2, this.attempt), this.maxDelay);
    this.attempt++;
    this.reconnectTimer = setTimeout(() => {
      void this.connectLoop();
    }, delay);
  }
}
