package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This is the performance table shipped in v1.0.0-rc.52, before tenant_id.
type releasedReportingPerfMetric struct {
	Id             int    `gorm:"primaryKey"`
	ModelName      string `gorm:"size:128;uniqueIndex:idx_perf_model_group_bucket,priority:1"`
	Group          string `gorm:"column:group;size:64;uniqueIndex:idx_perf_model_group_bucket,priority:2"`
	BucketTs       int64  `gorm:"uniqueIndex:idx_perf_model_group_bucket,priority:3;index:idx_perf_bucket_ts"`
	RequestCount   int64  `gorm:"default:0"`
	SuccessCount   int64  `gorm:"default:0"`
	TotalLatencyMs int64  `gorm:"default:0"`
	TtftSumMs      int64  `gorm:"default:0"`
	TtftCount      int64  `gorm:"default:0"`
	OutputTokens   int64  `gorm:"default:0"`
	GenerationMs   int64  `gorm:"default:0"`
}

func (releasedReportingPerfMetric) TableName() string { return "perf_metrics" }

func TestTenantReportingDatabaseMatrix(t *testing.T) {
	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldMain, oldLog := common.MainDatabaseType(), common.LogDatabaseType()
	oldMaster, oldRedis, oldPath := common.IsMasterNode, common.RedisEnabled, common.SQLitePath
	oldExport, oldConsume := common.DataExportEnabled, common.LogConsumeEnabled
	common.IsMasterNode, common.RedisEnabled, common.DataExportEnabled, common.LogConsumeEnabled = true, false, false, true
	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMain, oldLog)
		common.IsMasterNode, common.RedisEnabled, common.SQLitePath = oldMaster, oldRedis, oldPath
		common.DataExportEnabled, common.LogConsumeEnabled = oldExport, oldConsume
	})
	require.NoError(t, i18n.Init())
	for _, tc := range []struct {
		kind, env string
		typ       common.DatabaseType
	}{
		{"sqlite", "", common.DatabaseTypeSQLite}, {"mysql", "AUDIT_MYSQL_DSN", common.DatabaseTypeMySQL},
		{"postgres", "AUDIT_POSTGRES_DSN", common.DatabaseTypePostgreSQL}, {"clickhouse", "AUDIT_CLICKHOUSE_DSN", common.DatabaseTypeClickHouse},
	} {
		for _, upgrade := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/upgrade_from_rc52=%v", tc.kind, upgrade), func(t *testing.T) {
				dsn := os.Getenv(tc.env)
				if tc.env != "" && dsn == "" {
					t.Skip(tc.env + " is not configured")
				}
				mainKind, mainDSN, mainType := tc.kind, dsn, tc.typ
				if tc.kind == "clickhouse" {
					mainKind, mainDSN, mainType = "sqlite", "", common.DatabaseTypeSQLite
				}
				db, isolatedDSN := newAuditTestDatabase(t, mainKind, mainDSN)
				model.DB, model.LOG_DB = db, db
				common.SetDatabaseTypes(mainType, mainType)
				if mainKind == "sqlite" {
					common.SQLitePath = isolatedDSN
					t.Setenv("SQL_DSN", "local")
				} else {
					t.Setenv("SQL_DSN", isolatedDSN)
				}
				t.Setenv("LOG_SQL_DSN", "")
				now := time.Now().Unix()
				hour := now - now%3600
				if upgrade {
					require.NoError(t, db.AutoMigrate(&releasedReportingPerfMetric{}))
					require.NoError(t, db.Create(&releasedReportingPerfMetric{ModelName: "legacy", Group: "default", BucketTs: hour, RequestCount: 7, SuccessCount: 7}).Error)
				}
				for range 2 {
					require.NoError(t, model.InitDB())
					require.NoError(t, model.InitLogDB())
				}
				if tc.kind == "clickhouse" {
					logDB, logDSN := newAuditTestDatabase(t, tc.kind, dsn)
					if upgrade {
						require.NoError(t, logDB.Exec(releasedClickHouseLogSchema).Error)
					}
					t.Setenv("LOG_SQL_DSN", logDSN)
					for range 2 {
						require.NoError(t, model.InitLogDB())
					}
				}
				var version string
				sql := "SELECT version()"
				if tc.kind == "sqlite" {
					sql = "SELECT sqlite_version()"
				}
				require.NoError(t, model.LOG_DB.Raw(sql).Scan(&version).Error)
				t.Logf("log database version: %s", version)
				require.NoError(t, authz.Init(model.DB))
				var def model.Tenant
				require.NoError(t, model.DB.Where("slug = ?", "default").First(&def).Error)
				if upgrade {
					rows, err := model.GetPerfMetrics("legacy", "default", hour, hour, model.TenantQueryScope{TenantID: def.ID, IsDefault: true})
					require.NoError(t, err)
					require.Len(t, rows, 1)
					assert.EqualValues(t, 7, rows[0].RequestCount)
					assert.False(t, model.DB.Migrator().HasIndex(&model.PerfMetric{}, "idx_perf_model_group_bucket"))
				}
				verifyTenantReporting(t, now, hour)
			})
		}
	}
}

func verifyTenantReporting(t *testing.T, now, hour int64) {
	t.Helper()
	user := model.User{Username: "reporter", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "reporter"}
	require.NoError(t, model.DB.Create(&user).Error)
	tenants := []model.Tenant{{Slug: "report-a", Name: "A", Status: common.UserStatusEnabled}, {Slug: "report-b", Name: "B", Status: common.UserStatusEnabled}}
	for i := range tenants {
		require.NoError(t, model.DB.Create(&tenants[i]).Error)
		role := common.RoleCommonUser
		if i == 0 {
			role = common.RoleAdminUser
		}
		require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[i].ID, UserID: user.Id, Role: role, Status: common.UserStatusEnabled, Group: "default"}).Error)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set("tenant_id", tenants[i].ID)
		c.Set(common.RequestIdKey, fmt.Sprintf("tenant-report-%d", i))
		other := model.NewLogOther()
		other.SetAdmin("admin_marker", "admin-only")
		other.SetRoot("root_marker", "root-only")
		model.RecordConsumeLog(c, user.Id, model.RecordConsumeLogParams{ModelName: "same-model", TokenName: "same-key", Quota: (i + 1) * 100, PromptTokens: (i + 1) * 10, Other: other, Group: "default", TokenId: 123})
		require.NoError(t, model.DB.Create(&model.QuotaData{TenantID: tenants[i].ID, UserID: user.Id, Username: user.Username, ModelName: "same-model", CreatedAt: now, TokenUsed: (i + 1) * 10, Quota: (i + 1) * 100, Count: i + 1, UseGroup: "default"}).Error)
		require.NoError(t, model.UpsertPerfMetric(&model.PerfMetric{TenantID: tenants[i].ID, ModelName: "same-model", Group: "default", BucketTs: hour, RequestCount: int64(i + 1), SuccessCount: 1, TotalLatencyMs: int64((i + 1) * 100)}))
		model.RecordOperationAuditLog(user.Id, common.RoleAdminUser, "channel updated", "", "channel.update", map[string]any{"id": 42, "target_tenant_id": tenants[i].ID}, &model.AuditAdminInfo{AdminID: user.Id}, nil, c)
	}
	model.RecordAuditLog(nil, model.AuditLog{UserId: user.Id, Username: user.Username, ActorRole: common.RoleCommonUser, Category: model.AuditCategorySecurity, Action: "user.password_change", Success: true})
	for i, tenant := range tenants {
		scope := model.TenantQueryScope{TenantID: tenant.ID}
		filter := model.LogFilter{Tenant: scope}
		logs, count, err := model.GetUserLogs(user.Id, filter, 0, 10)
		require.NoError(t, err)
		require.Len(t, logs, 1)
		assert.EqualValues(t, 1, count)
		assert.Equal(t, (i+1)*100, logs[0].Quota)
		assert.NotContains(t, logs[0].Other, "admin-only")
		assert.NotContains(t, logs[0].Other, "root-only")
		logs, count, err = model.GetAllLogs(filter, 0, 10)
		require.NoError(t, err)
		require.Len(t, logs, 1)
		assert.EqualValues(t, 1, count)
		model.FormatAdminLogs(logs)
		assert.Contains(t, logs[0].Other, "admin-only")
		assert.NotContains(t, logs[0].Other, "root-only")
		stat, err := model.SumUsedQuota(model.LogTypeConsume, now-60, now+60, "same-model", "", "", 0, "", model.LogFilter{Tenant: scope, UserID: user.Id})
		require.NoError(t, err)
		assert.Equal(t, (i+1)*100, stat.Quota)
		assert.EqualValues(t, 1, stat.Rpm)
		assert.Equal(t, (i+1)*10, stat.Tpm)
		exported := []*model.Log{}
		require.NoError(t, model.StreamUserLogs(context.Background(), user.Id, filter, func(log *model.Log) error { exported = append(exported, log); return nil }))
		require.Len(t, exported, 1)
		assert.Equal(t, tenant.ID, exported[0].TenantID)
		exported = nil
		require.NoError(t, model.StreamAllLogs(context.Background(), filter, common.RoleAdminUser, func(log *model.Log) error { exported = append(exported, log); return nil }))
		require.Len(t, exported, 1)
		assert.Equal(t, tenant.ID, exported[0].TenantID)
		assert.NotContains(t, exported[0].Other, "root-only")
		logs, err = model.GetLogByTokenId(123, scope)
		require.NoError(t, err)
		require.Len(t, logs, 1)
		assert.Equal(t, tenant.ID, logs[0].TenantID)
		dates, err := model.GetQuotaDataByUserId(user.Id, now-1, now+1, scope)
		require.NoError(t, err)
		require.Len(t, dates, 1)
		assert.Equal(t, (i+1)*100, dates[0].Quota)
		dates, err = model.GetAllQuotaDates(now-1, now+1, "", scope)
		require.NoError(t, err)
		require.Len(t, dates, 1)
		assert.Equal(t, (i+1)*10, dates[0].TokenUsed)
		flow, err := model.GetFlowQuotaData(now-1, now+1, "", user.Id, common.RoleCommonUser, scope)
		require.NoError(t, err)
		require.Len(t, flow, 1)
		assert.Equal(t, (i+1)*100, flow[0].Quota)
		snapshot, err := service.GetRankingsSnapshot("today", scope)
		require.NoError(t, err)
		require.Len(t, snapshot.Models, 1)
		assert.EqualValues(t, (i+1)*10, snapshot.Models[0].TotalTokens)
		totals, err := model.GetRankingQuotaTotals(now-1, now+1, scope)
		require.NoError(t, err)
		require.Len(t, totals, 1)
		assert.EqualValues(t, (i+1)*10, totals[0].TotalTokens)
		buckets, err := model.GetRankingQuotaBuckets(now-1, now+1, 3600, scope)
		require.NoError(t, err)
		require.Len(t, buckets, 1)
		assert.EqualValues(t, (i+1)*10, buckets[0].Tokens)
		metrics, err := perfmetrics.QuerySummaryAllForTenant(scope, 24, []string{"default"}, "same-model")
		require.NoError(t, err)
		require.Len(t, metrics.Models, 1)
		assert.EqualValues(t, i+1, metrics.Models[0].RequestCount)
		events, count, err := model.GetAuditLogs(model.AuditLogFilter{TenantID: &tenant.ID}, 0, 10, common.RoleAdminUser)
		require.NoError(t, err)
		require.Len(t, events, 1)
		assert.EqualValues(t, 1, count)
		assert.Equal(t, tenant.ID, events[0].TenantID)
		assert.Equal(t, user.Id, events[0].UserId)
		encodedID, err := common.Marshal(events[0].Other.Op.Params["id"])
		require.NoError(t, err)
		assert.Equal(t, "42", string(encodedID))
	}
	global := 0
	events, count, err := model.GetAuditLogs(model.AuditLogFilter{TenantID: &global, UserId: user.Id}, 0, 10, common.RoleAdminUser)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.EqualValues(t, 1, count)
	assert.Equal(t, "user.password_change", events[0].Action)
	// Real authentication must elevate the tenant administrator only inside A.
	_, jwt := createAccessTokenTestSession(t, user.Id, "tenant-report-session")
	engine := gin.New()
	engine.Use(middleware.RejectUnmigratedTenantRoutes())
	engine.GET("/api/log/", middleware.AdminAuth(), GetAllLogs)
	engine.GET("/api/log/export", middleware.AdminAuth(), ExportAllLogs)
	engine.GET("/api/log/self", middleware.UserAuth(), GetUserLogs)
	engine.GET("/api/log/self/export", middleware.UserAuth(), ExportUserLogs)
	engine.GET("/api/log/self/stat", middleware.UserAuth(), GetLogsSelfStat)
	engine.GET("/api/data/", middleware.AdminAuth(), GetAllQuotaDates)
	engine.GET("/api/rankings", middleware.UserAuth(), GetRankings)
	engine.GET("/api/audit", middleware.AdminAuth(), GetAuditLogs)
	engine.GET("/api/audit/self", middleware.UserAuth(), GetAuditLogs)
	for _, path := range []string{"/api/log/?tenant=report-a", "/api/log/export?tenant=report-a", "/api/log/self?tenant=report-b", "/api/log/self/export?tenant=report-b", "/api/log/self/stat?tenant=report-b", "/api/data/?tenant=report-a", "/api/rankings?tenant=report-b", "/api/audit?tenant=report-a"} {
		response := auditRequest(engine, http.MethodGet, path, jwt)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		assert.Contains(t, response.Body.String(), `"success":true`)
	}
	assert.Equal(t, http.StatusForbidden, auditRequest(engine, http.MethodGet, "/api/log/?tenant=report-b", jwt).Code)
	assert.Equal(t, http.StatusForbidden, auditRequest(engine, http.MethodGet, "/api/log/export?tenant=report-b", jwt).Code)
	assert.Equal(t, http.StatusForbidden, auditRequest(engine, http.MethodGet, "/api/log/self?tenant=missing", jwt).Code)
	// Platform-level tenant membership audit without tenant_scope resolves tenant_id from params.
	model.RecordOperationAuditLog(user.Id, common.RoleRootUser, "member removed", "", "tenant.membership_remove", map[string]any{"tenant_id": tenants[1].ID, "target_user_id": user.Id}, &model.AuditAdminInfo{AdminID: user.Id}, nil)
	bEvents, bCount, err := model.GetAuditLogs(model.AuditLogFilter{TenantID: &tenants[1].ID}, 0, 10, common.RoleRootUser)
	require.NoError(t, err)
	assert.EqualValues(t, 2, bCount)
	require.Len(t, bEvents, 2)
	// An account audit remains available without an active tenant membership.
	require.NoError(t, model.DB.Model(&model.TenantMembership{}).Where("user_id = ?", user.Id).Update("status", model.TenantMembershipRemoved).Error)
	response := auditRequest(engine, http.MethodGet, "/api/audit/self", jwt)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "user.password_change")
}
