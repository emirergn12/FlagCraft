package evaluator

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"flagcraft/internal/domain"
)

// Evaluator evaluates feature flags against a given context
type Evaluator struct{}

// NewEvaluator creates a new instance of Evaluator
func NewEvaluator() *Evaluator {
	return &Evaluator{}
}

// Evaluate evaluates a single feature flag against the provided evaluation context.
// Designed for microsecond/sub-millisecond evaluation speed with zero network/disk I/O.
func (e *Evaluator) Evaluate(flag *domain.Flag, ctx *domain.EvaluationContext) *domain.EvaluationResult {
	start := time.Now()

	// Guard against nil flag or nil context
	if flag == nil {
		return &domain.EvaluationResult{
			Enabled:              false,
			Reason:               "NIL_FLAG",
			EvaluationDurationNs: time.Since(start).Nanoseconds(),
		}
	}

	if ctx == nil {
		ctx = &domain.EvaluationContext{}
	}

	// 1. If flag is globally disabled
	if !flag.Enabled {
		return &domain.EvaluationResult{
			FlagKey:              flag.Key,
			Enabled:              false,
			Value:                flag.DefaultValue,
			Reason:               "FLAG_DISABLED",
			EvaluationDurationNs: time.Since(start).Nanoseconds(),
		}
	}

	// 2. Evaluate targeting rules in defined order
	for _, rule := range flag.Rules {
		if !rule.Enabled {
			continue
		}

		matched := e.matchRule(&rule, ctx)
		if matched {
			// Rule-level percentage rollout check (if specified)
			if rule.Percentage > 0 && rule.Percentage < 100 {
				targetAttr := flag.RolloutAttribute
				if targetAttr == "" {
					targetAttr = "userId"
				}
				attrVal, _ := ctx.GetAttribute(targetAttr)
				targetKey := fmt.Sprintf("%v", attrVal)
				if !IsInRollout(flag.Key+":rule:"+rule.ID, targetKey, rule.Percentage) {
					continue // Not in this rule's rollout bucket, check next rule
				}
			}

			// Determine enabled boolean state based on serve value
			enabledState := true
			if boolVal, ok := rule.ServeValue.(bool); ok {
				enabledState = boolVal
			}

			return &domain.EvaluationResult{
				FlagKey:              flag.Key,
				Enabled:              enabledState,
				Value:                rule.ServeValue,
				MatchedRuleID:        rule.ID,
				Reason:               "RULE_MATCH",
				EvaluationDurationNs: time.Since(start).Nanoseconds(),
			}
		}
	}

	// 3. Flag-level percentage rollout check
	targetAttr := flag.RolloutAttribute
	if targetAttr == "" {
		targetAttr = "userId"
	}
	attrVal, hasAttr := ctx.GetAttribute(targetAttr)
	targetKey := ""
	if hasAttr && attrVal != nil {
		targetKey = fmt.Sprintf("%v", attrVal)
	}

	if targetKey != "" && flag.RolloutPercentage > 0 {
		if IsInRollout(flag.Key, targetKey, flag.RolloutPercentage) {
			serveVal := flag.DefaultValue
			if flag.Type == domain.FlagTypeBoolean {
				serveVal = true
			}
			return &domain.EvaluationResult{
				FlagKey:              flag.Key,
				Enabled:              true,
				Value:                serveVal,
				Reason:               "ROLLOUT_MATCH",
				EvaluationDurationNs: time.Since(start).Nanoseconds(),
			}
		}
		// If target attribute was present but bucket exceeded rollout percentage
		return &domain.EvaluationResult{
			FlagKey:              flag.Key,
			Enabled:              false,
			Value:                flag.DefaultValue,
			Reason:               "ROLLOUT_EXCLUDED",
			EvaluationDurationNs: time.Since(start).Nanoseconds(),
		}
	}

	// 4. If rollout is 100%, always enabled
	if flag.RolloutPercentage >= 100 {
		serveVal := flag.DefaultValue
		if flag.Type == domain.FlagTypeBoolean {
			serveVal = true
		}
		return &domain.EvaluationResult{
			FlagKey:              flag.Key,
			Enabled:              true,
			Value:                serveVal,
			Reason:               "ROLLOUT_FULL",
			EvaluationDurationNs: time.Since(start).Nanoseconds(),
		}
	}

	// 5. Default fallback
	return &domain.EvaluationResult{
		FlagKey:              flag.Key,
		Enabled:              false,
		Value:                flag.DefaultValue,
		Reason:               "DEFAULT_FALLBACK",
		EvaluationDurationNs: time.Since(start).Nanoseconds(),
	}
}

// EvaluateAll evaluates a slice of flags against a single context
func (e *Evaluator) EvaluateAll(flags []*domain.Flag, ctx *domain.EvaluationContext) map[string]*domain.EvaluationResult {
	results := make(map[string]*domain.EvaluationResult, len(flags))
	for _, flag := range flags {
		results[flag.Key] = e.Evaluate(flag, ctx)
	}
	return results
}

// matchRule checks if a context matches the rule condition
func (e *Evaluator) matchRule(rule *domain.Rule, ctx *domain.EvaluationContext) bool {
	rawVal, exists := ctx.GetAttribute(rule.Attribute)
	if !exists || rawVal == nil {
		return false
	}

	strVal := fmt.Sprintf("%v", rawVal)

	switch rule.Operator {
	case domain.OpEquals:
		for _, v := range rule.Values {
			if strVal == v {
				return true
			}
		}
		return false

	case domain.OpNotEquals:
		for _, v := range rule.Values {
			if strVal == v {
				return false
			}
		}
		return true

	case domain.OpIn:
		for _, v := range rule.Values {
			if strVal == v {
				return true
			}
		}
		return false

	case domain.OpNotIn:
		for _, v := range rule.Values {
			if strVal == v {
				return false
			}
		}
		return true

	case domain.OpContains:
		for _, v := range rule.Values {
			if strings.Contains(strVal, v) {
				return true
			}
		}
		return false

	case domain.OpStartsWith:
		for _, v := range rule.Values {
			if strings.HasPrefix(strVal, v) {
				return true
			}
		}
		return false

	case domain.OpEndsWith:
		for _, v := range rule.Values {
			if strings.HasSuffix(strVal, v) {
				return true
			}
		}
		return false

	case domain.OpGreaterThan, domain.OpLessThan, domain.OpGreaterOrEqual, domain.OpLessOrEqual:
		numVal, err := strconv.ParseFloat(strVal, 64)
		if err != nil {
			return false
		}
		for _, v := range rule.Values {
			targetNum, err := strconv.ParseFloat(v, 64)
			if err != nil {
				continue
			}
			switch rule.Operator {
			case domain.OpGreaterThan:
				if numVal > targetNum {
					return true
				}
			case domain.OpLessThan:
				if numVal < targetNum {
					return true
				}
			case domain.OpGreaterOrEqual:
				if numVal >= targetNum {
					return true
				}
			case domain.OpLessOrEqual:
				if numVal <= targetNum {
					return true
				}
			}
		}
		return false

	case domain.OpPercentage:
		if rule.Percentage <= 0 {
			return false
		}
		return IsInRollout(rule.FlagID+":rule:"+rule.ID, strVal, rule.Percentage)

	default:
		return false
	}
}

