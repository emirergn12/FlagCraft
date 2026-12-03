export type FlagType = "BOOLEAN" | "STRING" | "NUMBER" | "JSON";

export type FlagStatus = "ACTIVE" | "STALE" | "DEAD" | "ARCHIVED";

export type RuleOperator =
  | "EQUALS"
  | "NOT_EQUALS"
  | "IN"
  | "NOT_IN"
  | "CONTAINS"
  | "STARTS_WITH"
  | "ENDS_WITH"
  | "GREATER_THAN"
  | "LESS_THAN"
  | "GREATER_OR_EQUAL"
  | "LESS_OR_EQUAL"
  | "PERCENTAGE";

export interface Rule {
  id: string;
  flag_id?: string;
  order: number;
  attribute: string;
  operator: RuleOperator;
  values: string[];
  serve_value: unknown;
  percentage?: number;
  enabled: boolean;
}

export interface Flag {
  id?: string;
  tenant_id?: string;
  environment_id?: string;
  key: string;
  name?: string;
  description?: string;
  type: FlagType;
  enabled: boolean;
  rollout_percentage: number;
  rollout_attribute?: string;
  default_value: unknown;
  status?: FlagStatus;
  tags?: string[];
  rules?: Rule[];
  created_at?: string;
  updated_at?: string;
}

export interface EvaluationContext {
  userId?: string;
  user_id?: string;
  ip?: string;
  country?: string;
  role?: string;
  email?: string;
  attributes?: Record<string, unknown>;
}

export interface EvaluationResult<T = unknown> {
  flagKey: string;
  enabled: boolean;
  value: T;
  matchedRuleId?: string;
  reason: string;
  evaluationDurationMs: number;
}

export interface FlagEvent {
  type:
    | "FLAG_CREATED"
    | "FLAG_UPDATED"
    | "FLAG_DELETED"
    | "FLAG_TOGGLED"
    | "AUTO_ROLLBACK"
    | "DEAD_FLAG_DETECTED"
    | "DEAD_FLAG_PR_CREATED"
    | "INITIAL_SYNC"
    | "PING";
  tenant_id: string;
  environment_id: string;
  flag_key?: string;
  flag?: Flag;
  flags?: Flag[];
  actor?: string;
  reason?: string;
  timestamp: string;
}

export interface FlagCraftConfig {
  /** Base URL of the FlagCraft server, e.g. "http://localhost:8080" */
  baseUrl: string;
  /** Tenant identifier (multi-tenant isolation) */
  tenantId: string;
  /** Environment identifier, e.g. "production", "staging", "dev" */
  environmentId: string;
  /** Optional API key sent as X-API-Key header */
  apiKey?: string;
  /** Enable real-time SSE streaming listener (default: true) */
  streaming?: boolean;
  /** Initial reconnect delay in milliseconds (default: 1000) */
  reconnectBaseDelayMs?: number;
  /** Maximum reconnect delay in milliseconds (default: 30000) */
  reconnectMaxDelayMs?: number;
  /** Offline-first bootstrap flags loaded immediately before network sync */
  bootstrapFlags?: Flag[];
  /** Default fallback values per flag key when flag is absent in cache */
  defaultValues?: Record<string, unknown>;
  /** Custom fetch implementation (useful for older runtimes or testing) */
  fetchFn?: typeof fetch;
  /** Optional logger callback for warnings/errors */
  onError?: (err: Error) => void;
}
