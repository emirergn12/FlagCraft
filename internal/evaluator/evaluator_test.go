package evaluator

import (
	"fmt"
	"math"
	"testing"
	"time"

	"flagcraft/internal/domain"
)

// TestMurmur3Determinism ensures that Murmur3 hashing is consistent and reproducible
func TestMurmur3Determinism(t *testing.T) {
	key := "test-feature-flag:user-12345"
	hash1 := Murmur3_32([]byte(key), 0)
	hash2 := Murmur3_32([]byte(key), 0)

	if hash1 != hash2 {
		t.Fatalf("Expected deterministic hash, got %d and %d", hash1, hash2)
	}

	bucket1 := ComputeBucket("test-feature-flag", "user-12345")
	bucket2 := ComputeBucket("test-feature-flag", "user-12345")
	if bucket1 != bucket2 {
		t.Fatalf("Expected deterministic bucket, got %f and %f", bucket1, bucket2)
	}
	if bucket1 < 0.0 || bucket1 >= 100.0 {
		t.Fatalf("Bucket %f is out of [0, 100) range", bucket1)
	}
}

// TestMurmur3Distribution tests that 10,000 keys distribute evenly across 10% rollout bucket
func TestMurmur3Distribution(t *testing.T) {
	flagKey := "search-algorithm-v2"
	totalUsers := 10000
	targetPercentage := 25 // 25% rollout

	inBucketCount := 0
	for i := 0; i < totalUsers; i++ {
		userId := fmt.Sprintf("user-%06d", i)
		if IsInRollout(flagKey, userId, targetPercentage) {
			inBucketCount++
		}
	}

	actualPercentage := (float64(inBucketCount) / float64(totalUsers)) * 100.0
	// Murmur3 uniform distribution should be within ±2% tolerance for 10k items
	if math.Abs(actualPercentage-float64(targetPercentage)) > 2.0 {
		t.Fatalf("Distribution outside tolerance: expected ~%d%%, got %.2f%%", targetPercentage, actualPercentage)
	}
}

// TestEvaluatorDisabledFlag verifies disabled flag returns default value
func TestEvaluatorDisabledFlag(t *testing.T) {
	ev := NewEvaluator()
	flag := &domain.Flag{
		Key:          "dark-mode",
		Type:         domain.FlagTypeBoolean,
		Enabled:      false,
		DefaultValue: false,
		Rules: []domain.Rule{
			{
				ID:         "r1",
				Attribute:  "role",
				Operator:   domain.OpEquals,
				Values:     []string{"admin"},
				ServeValue: true,
				Enabled:    true,
			},
		},
	}

	ctx := &domain.EvaluationContext{
		Role: "admin",
	}

	res := ev.Evaluate(flag, ctx)
	if res.Enabled {
		t.Errorf("Expected flag to be disabled, got enabled")
	}
	if res.Reason != "FLAG_DISABLED" {
		t.Errorf("Expected reason FLAG_DISABLED, got %s", res.Reason)
	}
	if res.Value != false {
		t.Errorf("Expected default value false, got %v", res.Value)
	}
}

// TestEvaluatorRoleAndCountryRules tests attribute targeting (role, country, IP)
func TestEvaluatorRoleAndCountryRules(t *testing.T) {
	ev := NewEvaluator()

	flag := &domain.Flag{
		Key:          "beta-dashboard",
		Type:         domain.FlagTypeBoolean,
		Enabled:      true,
		DefaultValue: false,
		Rules: []domain.Rule{
			{
				ID:         "r-vip",
				Order:      1,
				Attribute:  "role",
				Operator:   domain.OpIn,
				Values:     []string{"vip", "staff", "admin"},
				ServeValue: true,
				Enabled:    true,
			},
			{
				ID:         "r-country",
				Order:      2,
				Attribute:  "country",
				Operator:   domain.OpEquals,
				Values:     []string{"TR", "DE"},
				ServeValue: true,
				Enabled:    true,
			},
			{
				ID:         "r-ip-subnet",
				Order:      3,
				Attribute:  "ip",
				Operator:   domain.OpStartsWith,
				Values:     []string{"192.168.1.", "10.0."},
				ServeValue: true,
				Enabled:    true,
			},
		},
	}

	// 1. VIP role matches rule 1
	ctxVIP := &domain.EvaluationContext{
		UserID:  "usr-1",
		Role:    "vip",
		Country: "US",
		IP:      "8.8.8.8",
	}
	resVIP := ev.Evaluate(flag, ctxVIP)
	if !resVIP.Enabled || resVIP.MatchedRuleID != "r-vip" {
		t.Errorf("Expected r-vip match, got %+v", resVIP)
	}

	// 2. TR country matches rule 2
	ctxTR := &domain.EvaluationContext{
		UserID:  "usr-2",
		Role:    "member",
		Country: "TR",
		IP:      "8.8.8.8",
	}
	resTR := ev.Evaluate(flag, ctxTR)
	if !resTR.Enabled || resTR.MatchedRuleID != "r-country" {
		t.Errorf("Expected r-country match, got %+v", resTR)
	}

	// 3. IP prefix matches rule 3
	ctxIP := &domain.EvaluationContext{
		UserID:  "usr-3",
		Role:    "member",
		Country: "FR",
		IP:      "192.168.1.42",
	}
	resIP := ev.Evaluate(flag, ctxIP)
	if !resIP.Enabled || resIP.MatchedRuleID != "r-ip-subnet" {
		t.Errorf("Expected r-ip-subnet match, got %+v", resIP)
	}

	// 4. No rules match -> fallback to default
	ctxNone := &domain.EvaluationContext{
		UserID:  "usr-4",
		Role:    "member",
		Country: "FR",
		IP:      "1.1.1.1",
	}
	resNone := ev.Evaluate(flag, ctxNone)
	if resNone.Enabled || resNone.Reason != "DEFAULT_FALLBACK" {
		t.Errorf("Expected default fallback, got %+v", resNone)
	}
}

// TestEvaluatorNumericAndCustomAttributes tests greater/less than comparisons
func TestEvaluatorNumericAndCustomAttributes(t *testing.T) {
	ev := NewEvaluator()

	flag := &domain.Flag{
		Key:          "loyal-customer-discount",
		Type:         domain.FlagTypeString,
		Enabled:      true,
		DefaultValue: "0%",
		Rules: []domain.Rule{
			{
				ID:         "r-tier-3",
				Order:      1,
				Attribute:  "accountAgeDays",
				Operator:   domain.OpGreaterThan,
				Values:     []string{"365"},
				ServeValue: "30%",
				Enabled:    true,
			},
			{
				ID:         "r-tier-2",
				Order:      2,
				Attribute:  "accountAgeDays",
				Operator:   domain.OpGreaterOrEqual,
				Values:     []string{"180"},
				ServeValue: "15%",
				Enabled:    true,
			},
		},
	}

	ctxOld := &domain.EvaluationContext{
		UserID: "user-400days",
		Attributes: map[string]any{
			"accountAgeDays": 400,
		},
	}
	resOld := ev.Evaluate(flag, ctxOld)
	if resOld.Value != "30%" || resOld.MatchedRuleID != "r-tier-3" {
		t.Errorf("Expected 30%% discount, got %v", resOld.Value)
	}

	ctxMid := &domain.EvaluationContext{
		UserID: "user-180days",
		Attributes: map[string]any{
			"accountAgeDays": 180,
		},
	}
	resMid := ev.Evaluate(flag, ctxMid)
	if resMid.Value != "15%" || resMid.MatchedRuleID != "r-tier-2" {
		t.Errorf("Expected 15%% discount, got %v", resMid.Value)
	}

	ctxNew := &domain.EvaluationContext{
		UserID: "user-30days",
		Attributes: map[string]any{
			"accountAgeDays": 30,
		},
	}
	resNew := ev.Evaluate(flag, ctxNew)
	if resNew.Value != "0%" || resNew.Reason != "DEFAULT_FALLBACK" {
		t.Errorf("Expected 0%% discount fallback, got %v", resNew.Value)
	}
}

// TestEvaluatorRolloutPercentage tests gradual rollouts (e.g. 10%, 50%, 100%, 0%)
func TestEvaluatorRolloutPercentage(t *testing.T) {
	ev := NewEvaluator()

	flag := &domain.Flag{
		Key:               "new-checkout-flow",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 50, // 50% rollout
		RolloutAttribute:  "userId",
		DefaultValue:      false,
	}

	// Stable rollout check: same user evaluated 10 times must always get identical result
	userA := &domain.EvaluationContext{UserID: "alice-99"}
	userB := &domain.EvaluationContext{UserID: "bob-42"}

	resAFirst := ev.Evaluate(flag, userA)
	resBFirst := ev.Evaluate(flag, userB)

	for i := 0; i < 10; i++ {
		resA := ev.Evaluate(flag, userA)
		if resA.Enabled != resAFirst.Enabled {
			t.Fatalf("Inconsistent rollout evaluation for user alice at iteration %d", i)
		}
		resB := ev.Evaluate(flag, userB)
		if resB.Enabled != resBFirst.Enabled {
			t.Fatalf("Inconsistent rollout evaluation for user bob at iteration %d", i)
		}
	}

	// 100% rollout flag must always be enabled
	flag100 := &domain.Flag{
		Key:               "full-rollout-flag",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 100,
		DefaultValue:      false,
	}
	for i := 0; i < 50; i++ {
		ctx := &domain.EvaluationContext{UserID: fmt.Sprintf("random-user-%d", i)}
		res := ev.Evaluate(flag100, ctx)
		if !res.Enabled {
			t.Fatalf("Expected 100%% rollout flag to be enabled for user %s", ctx.UserID)
		}
	}

	// 0% rollout flag must always be disabled
	flag0 := &domain.Flag{
		Key:               "zero-rollout-flag",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 0,
		DefaultValue:      false,
	}
	for i := 0; i < 50; i++ {
		ctx := &domain.EvaluationContext{UserID: fmt.Sprintf("random-user-%d", i)}
		res := ev.Evaluate(flag0, ctx)
		if res.Enabled {
			t.Fatalf("Expected 0%% rollout flag to be disabled for user %s", ctx.UserID)
		}
	}
}

// TestEvaluatorLatencySubMillisecond asserts that every evaluation finishes in under 1 millisecond (< 1,000,000 ns)
func TestEvaluatorLatencySubMillisecond(t *testing.T) {
	ev := NewEvaluator()

	flag := &domain.Flag{
		Key:               "perf-test-flag",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 50,
		RolloutAttribute:  "userId",
		DefaultValue:      false,
		Rules: []domain.Rule{
			{
				ID:        "r1",
				Order:     1,
				Attribute: "role",
				Operator:  domain.OpIn,
				Values:    []string{"beta", "tester"},
			},
			{
				ID:        "r2",
				Order:     2,
				Attribute: "country",
				Operator:  domain.OpEquals,
				Values:    []string{"US", "GB", "DE", "TR"},
			},
		},
	}

	ctx := &domain.EvaluationContext{
		UserID:  "test-user-latency",
		Role:    "member",
		Country: "TR",
		IP:      "192.168.1.1",
	}

	// Warm up
	for i := 0; i < 100; i++ {
		ev.Evaluate(flag, ctx)
	}

	// Measure 1,000 evaluations
	for i := 0; i < 1000; i++ {
		res := ev.Evaluate(flag, ctx)
		// Evaluation duration in nanoseconds
		if res.EvaluationDurationNs > int64(time.Millisecond) {
			t.Fatalf("Evaluation exceeded 1ms limit: %d ns", res.EvaluationDurationNs)
		}
	}
}

// BenchmarkEvaluator benchmarks single evaluation throughput
func BenchmarkEvaluator(b *testing.B) {
	ev := NewEvaluator()
	flag := &domain.Flag{
		Key:               "benchmark-flag",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 35,
		RolloutAttribute:  "userId",
		DefaultValue:      false,
		Rules: []domain.Rule{
			{
				ID:         "r1",
				Order:      1,
				Attribute:  "role",
				Operator:   domain.OpIn,
				Values:     []string{"admin", "owner"},
				ServeValue: true,
				Enabled:    true,
			},
			{
				ID:         "r2",
				Order:      2,
				Attribute:  "country",
				Operator:   domain.OpEquals,
				Values:     []string{"TR"},
				ServeValue: true,
				Enabled:    true,
			},
		},
	}

	ctx := &domain.EvaluationContext{
		UserID:  "benchmark-user-123456",
		Role:    "user",
		Country: "TR",
		IP:      "192.168.1.1",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ev.Evaluate(flag, ctx)
	}
}

// BenchmarkMurmur3_32 benchmarks hash performance
func BenchmarkMurmur3_32(b *testing.B) {
	data := []byte("flag-checkout-v2:user-id-9876543210")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Murmur3_32(data, 0)
	}
}

