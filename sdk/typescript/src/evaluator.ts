import { EvaluationContext, EvaluationResult, Flag, Rule } from "./types";
import { isInRollout } from "./murmur3";

export function extractAttribute(
  ctx: EvaluationContext | undefined,
  attrName: string
): unknown {
  if (!ctx) return undefined;

  switch (attrName) {
    case "userId":
    case "user_id":
    case "id":
      return ctx.userId ?? ctx.user_id ?? ctx.attributes?.[attrName];
    case "ip":
    case "client_ip":
      return ctx.ip ?? ctx.attributes?.[attrName];
    case "country":
    case "country_code":
      return ctx.country ?? ctx.attributes?.[attrName];
    case "role":
    case "user_role":
      return ctx.role ?? ctx.attributes?.[attrName];
    case "email":
      return ctx.email ?? ctx.attributes?.[attrName];
    default:
      return ctx.attributes?.[attrName];
  }
}

function matchRule(rule: Rule, flagKey: string, ctx: EvaluationContext): boolean {
  const rawVal = extractAttribute(ctx, rule.attribute);
  if (rawVal === undefined || rawVal === null || rawVal === "") {
    return false;
  }

  const strVal = String(rawVal);
  const values = rule.values ?? [];

  switch (rule.operator) {
    case "EQUALS":
    case "IN":
      return values.includes(strVal);

    case "NOT_EQUALS":
    case "NOT_IN":
      return !values.includes(strVal);

    case "CONTAINS":
      return values.some((v) => strVal.includes(v));

    case "STARTS_WITH":
      return values.some((v) => strVal.startsWith(v));

    case "ENDS_WITH":
      return values.some((v) => strVal.endsWith(v));

    case "GREATER_THAN":
    case "LESS_THAN":
    case "GREATER_OR_EQUAL":
    case "LESS_OR_EQUAL": {
      const numVal = Number(strVal);
      if (Number.isNaN(numVal)) return false;
      return values.some((v) => {
        const target = Number(v);
        if (Number.isNaN(target)) return false;
        if (rule.operator === "GREATER_THAN") return numVal > target;
        if (rule.operator === "LESS_THAN") return numVal < target;
        if (rule.operator === "GREATER_OR_EQUAL") return numVal >= target;
        return numVal <= target;
      });
    }

    case "PERCENTAGE":
      if (!rule.percentage || rule.percentage <= 0) return false;
      return isInRollout(`${flagKey}:rule:${rule.id}`, strVal, rule.percentage);

    default:
      return false;
  }
}

/**
 * Evaluates a cached Flag purely in-memory with zero network I/O.
 */
export function evaluateFlag(
  flag: Flag | undefined,
  ctx: EvaluationContext = {},
  fallbackValue: unknown = false
): EvaluationResult {
  const start = performance.now();

  if (!flag) {
    return {
      flagKey: "",
      enabled: Boolean(fallbackValue),
      value: fallbackValue,
      reason: "FLAG_NOT_FOUND_FALLBACK",
      evaluationDurationMs: performance.now() - start,
    };
  }

  if (!flag.enabled) {
    return {
      flagKey: flag.key,
      enabled: false,
      value: flag.default_value ?? fallbackValue,
      reason: "FLAG_DISABLED",
      evaluationDurationMs: performance.now() - start,
    };
  }

  const rules = [...(flag.rules ?? [])].sort((a, b) => a.order - b.order);
  const rolloutAttr = flag.rollout_attribute || "userId";

  for (const rule of rules) {
    if (!rule.enabled) continue;
    if (!matchRule(rule, flag.key, ctx)) continue;

    if (rule.percentage && rule.percentage > 0 && rule.percentage < 100) {
      const targetVal = extractAttribute(ctx, rolloutAttr);
      const targetKey = targetVal !== undefined ? String(targetVal) : "";
      if (!isInRollout(`${flag.key}:rule:${rule.id}`, targetKey, rule.percentage)) {
        continue;
      }
    }

    const enabledState =
      typeof rule.serve_value === "boolean" ? rule.serve_value : true;

    return {
      flagKey: flag.key,
      enabled: enabledState,
      value: rule.serve_value,
      matchedRuleId: rule.id,
      reason: "RULE_MATCH",
      evaluationDurationMs: performance.now() - start,
    };
  }

  const attrVal = extractAttribute(ctx, rolloutAttr);
  const targetKey =
    attrVal !== undefined && attrVal !== null ? String(attrVal) : "";

  if (targetKey !== "" && flag.rollout_percentage > 0) {
    if (isInRollout(flag.key, targetKey, flag.rollout_percentage)) {
      const serveVal = flag.type === "BOOLEAN" ? true : flag.default_value;
      return {
        flagKey: flag.key,
        enabled: true,
        value: serveVal,
        reason: "ROLLOUT_MATCH",
        evaluationDurationMs: performance.now() - start,
      };
    }

    return {
      flagKey: flag.key,
      enabled: false,
      value: flag.default_value,
      reason: "ROLLOUT_EXCLUDED",
      evaluationDurationMs: performance.now() - start,
    };
  }

  if (flag.rollout_percentage >= 100) {
    const serveVal = flag.type === "BOOLEAN" ? true : flag.default_value;
    return {
      flagKey: flag.key,
      enabled: true,
      value: serveVal,
      reason: "ROLLOUT_FULL",
      evaluationDurationMs: performance.now() - start,
    };
  }

  return {
    flagKey: flag.key,
    enabled: false,
    value: flag.default_value,
    reason: "DEFAULT_FALLBACK",
    evaluationDurationMs: performance.now() - start,
  };
}
