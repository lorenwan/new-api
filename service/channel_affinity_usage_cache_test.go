package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

var channelAffinityTestSeq atomic.Int64

func affinityTestKeys(t *testing.T) (string, string) {
	t.Helper()
	key := fmt.Sprintf("%s:%d", t.Name(), channelAffinityTestSeq.Add(1))
	return key, key
}

func buildChannelAffinityStatsContextForTest(ruleName, usingGroup, keyFP string) *gin.Context {
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	setChannelAffinityContext(ctx, channelAffinityMeta{
		CacheKey:       fmt.Sprintf("test:%s:%s:%s", ruleName, usingGroup, keyFP),
		TTLSeconds:     600,
		RuleName:       ruleName,
		UsingGroup:     usingGroup,
		KeyFingerprint: keyFP,
	})
	return ctx
}

func TestObserveChannelAffinityUsageCacheByRelayFormat_ClaudeMode(t *testing.T) {
	ruleName, keyFP := affinityTestKeys(t)
	usingGroup := "default"
	ctx := buildChannelAffinityStatsContextForTest(ruleName, usingGroup, keyFP)

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 40,
		TotalTokens:      140,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 30,
		},
	}

	ObserveChannelAffinityUsageCacheByRelayFormat(ctx, usage, types.RelayFormatClaude)
	stats := GetChannelAffinityUsageCacheStats(ruleName, usingGroup, keyFP)

	require.EqualValues(t, 1, stats.Total)
	require.EqualValues(t, 1, stats.Hit)
	require.EqualValues(t, 100, stats.PromptTokens)
	require.EqualValues(t, 40, stats.CompletionTokens)
	require.EqualValues(t, 140, stats.TotalTokens)
	require.EqualValues(t, 30, stats.CachedTokens)
	require.Equal(t, cacheTokenRateModeCachedOverPromptPlusCached, stats.CachedTokenRateMode)
}

func TestObserveChannelAffinityUsageCacheByRelayFormat_MixedMode(t *testing.T) {
	ruleName, keyFP := affinityTestKeys(t)
	usingGroup := "default"
	ctx := buildChannelAffinityStatsContextForTest(ruleName, usingGroup, keyFP)

	openAIUsage := &dto.Usage{
		PromptTokens: 100,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 10,
		},
	}
	claudeUsage := &dto.Usage{
		PromptTokens: 80,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 20,
		},
	}

	ObserveChannelAffinityUsageCacheByRelayFormat(ctx, openAIUsage, types.RelayFormatOpenAI)
	ObserveChannelAffinityUsageCacheByRelayFormat(ctx, claudeUsage, types.RelayFormatClaude)
	stats := GetChannelAffinityUsageCacheStats(ruleName, usingGroup, keyFP)

	require.EqualValues(t, 2, stats.Total)
	require.EqualValues(t, 2, stats.Hit)
	require.EqualValues(t, 180, stats.PromptTokens)
	require.EqualValues(t, 30, stats.CachedTokens)
	require.Equal(t, cacheTokenRateModeMixed, stats.CachedTokenRateMode)
}

func TestObserveChannelAffinityUsageCacheByRelayFormat_UnsupportedModeKeepsEmpty(t *testing.T) {
	ruleName, keyFP := affinityTestKeys(t)
	usingGroup := "default"
	ctx := buildChannelAffinityStatsContextForTest(ruleName, usingGroup, keyFP)

	usage := &dto.Usage{
		PromptTokens: 100,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 25,
		},
	}

	ObserveChannelAffinityUsageCacheByRelayFormat(ctx, usage, types.RelayFormatGemini)
	stats := GetChannelAffinityUsageCacheStats(ruleName, usingGroup, keyFP)

	require.EqualValues(t, 1, stats.Total)
	require.EqualValues(t, 1, stats.Hit)
	require.EqualValues(t, 25, stats.CachedTokens)
	require.Equal(t, "", stats.CachedTokenRateMode)
}

func TestChannelAffinityCacheIsolatesTenants(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousSetting := operation_setting.GetChannelAffinitySetting()
	previousClone := *previousSetting
	t.Cleanup(func() {
		*previousSetting = previousClone
		ClearChannelAffinityCacheAll()
	})

	ruleName, affinityVal := affinityTestKeys(t)
	*previousSetting = operation_setting.ChannelAffinitySetting{
		Enabled:           true,
		DefaultTTLSeconds: 600,
		Rules: []operation_setting.ChannelAffinityRule{
			{
				Name:              ruleName,
				ModelRegex:        []string{"^gpt-4o$"},
				IncludeRuleName:   true,
				IncludeModelName:  true,
				IncludeUsingGroup: true,
				KeySources: []operation_setting.ChannelAffinityKeySource{
					{Type: "request_header", Key: "X-Affinity-Key"},
				},
			},
		},
	}

	newCtx := func(tenantID int, slug string) *gin.Context {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Header.Set("X-Affinity-Key", affinityVal)
		ctx.Request = req
		if tenantID > 0 {
			ctx.Set("tenant_id", tenantID)
			ctx.Set("tenant_slug", slug)
		}
		return ctx
	}

	ctxDefault := newCtx(1, "default")
	ctxA := newCtx(2, "alpha")
	ctxB := newCtx(3, "beta")

	_, found := GetPreferredChannelByAffinity(ctxA, "gpt-4o", "default")
	require.False(t, found)
	RecordChannelAffinity(ctxA, 101)

	_, found = GetPreferredChannelByAffinity(ctxB, "gpt-4o", "default")
	require.False(t, found)
	RecordChannelAffinity(ctxB, 202)

	_, found = GetPreferredChannelByAffinity(ctxDefault, "gpt-4o", "default")
	require.False(t, found)
	RecordChannelAffinity(ctxDefault, 303)

	chA, okA := GetPreferredChannelByAffinity(ctxA, "gpt-4o", "default")
	require.True(t, okA)
	require.Equal(t, 101, chA)

	chB, okB := GetPreferredChannelByAffinity(ctxB, "gpt-4o", "default")
	require.True(t, okB)
	require.Equal(t, 202, chB)

	chDef, okDef := GetPreferredChannelByAffinity(ctxDefault, "gpt-4o", "default")
	require.True(t, okDef)
	require.Equal(t, 303, chDef)

	// Usage stats cache is also partitioned by tenant.
	ObserveChannelAffinityUsageCacheByRelayFormat(ctxA, &dto.Usage{PromptTokens: 100, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 20}}, types.RelayFormatOpenAI)
	ObserveChannelAffinityUsageCacheByRelayFormat(ctxB, &dto.Usage{PromptTokens: 50, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 5}}, types.RelayFormatOpenAI)

	fp := affinityFingerprint(affinityVal)
	statsA := GetChannelAffinityUsageCacheStatsForTenant(2, false, ruleName, "default", fp)
	statsB := GetChannelAffinityUsageCacheStatsForTenant(3, false, ruleName, "default", fp)
	statsDef := GetChannelAffinityUsageCacheStatsForTenant(1, true, ruleName, "default", fp)
	require.EqualValues(t, 100, statsA.PromptTokens)
	require.EqualValues(t, 50, statsB.PromptTokens)
	require.EqualValues(t, 0, statsDef.PromptTokens)
}
