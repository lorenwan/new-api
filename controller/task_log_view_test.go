package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTaskLogDTOSeparatesUserAdminAndRootDetails(t *testing.T) {
	task := &model.Task{
		TaskID:   "task_public",
		Platform: "document-parser",
		PrivateData: model.TaskPrivateData{
			Key:            "channel-secret-canary",
			UpstreamTaskID: "upstream-private",
			NodeName:       "node-a",
			Execution: &model.TaskExecutionSnapshot{
				RequestID:   "request-public",
				RequestPath: "/v1/documents",
				TaskPlugin: &model.TaskPluginSnapshot{
					Key:     "document-parser",
					Name:    "Document Parser",
					Version: "1.2.3",
					Author: &model.TaskPluginAuthorSnapshot{
						Name: "Community Author",
						URL:  "https://plugins.example/author",
					},
					APIVersion: 1,
					Generation: 42,
				},
			},
		},
	}

	userView := tasksToDto([]*model.Task{task}, false, common.RoleCommonUser)[0]
	assert.Nil(t, userView.AdminInfo)
	assert.Nil(t, userView.RootInfo)

	adminView := tasksToDto([]*model.Task{task}, false, common.RoleAdminUser)[0]
	require.NotNil(t, adminView.AdminInfo)
	require.NotNil(t, adminView.AdminInfo.TaskPlugin)
	assert.Equal(t, "document-parser", adminView.AdminInfo.TaskPlugin.Key)
	assert.Equal(t, "Document Parser", adminView.AdminInfo.TaskPlugin.Name)
	assert.Equal(t, "1.2.3", adminView.AdminInfo.TaskPlugin.Version)
	require.NotNil(t, adminView.AdminInfo.TaskPlugin.Author)
	assert.Equal(t, "Community Author", adminView.AdminInfo.TaskPlugin.Author.Name)
	assert.Equal(t, "https://plugins.example/author", adminView.AdminInfo.TaskPlugin.Author.URL)
	assert.Equal(t, "request-public", adminView.AdminInfo.RequestID)
	assert.Equal(t, "/v1/documents", adminView.AdminInfo.RequestPath)
	assert.Nil(t, adminView.RootInfo)

	rootView := tasksToDto([]*model.Task{task}, false, common.RoleRootUser)[0]
	require.NotNil(t, rootView.AdminInfo)
	require.NotNil(t, rootView.RootInfo)
	require.NotNil(t, rootView.RootInfo.TaskPlugin)
	assert.Equal(t, 1, rootView.RootInfo.TaskPlugin.APIVersion)
	assert.Equal(t, uint64(42), rootView.RootInfo.TaskPlugin.Generation)
	assert.Equal(t, "upstream-private", rootView.RootInfo.UpstreamTaskID)
	assert.Equal(t, "node-a", rootView.RootInfo.NodeName)

	adminJSON, err := common.Marshal(adminView)
	require.NoError(t, err)
	assert.NotContains(t, string(adminJSON), "channel-secret-canary")
	assert.NotContains(t, string(adminJSON), "upstream-private")

	rootJSON, err := common.Marshal(rootView)
	require.NoError(t, err)
	assert.NotContains(t, string(rootJSON), "channel-secret-canary")
	assert.Contains(t, string(rootJSON), "upstream-private")
}

func TestTaskLogDTODoesNotInventHistoricalPluginProvenance(t *testing.T) {
	task := &model.Task{
		TaskID:   "task_without_snapshot",
		Platform: "document-parser",
	}

	adminView := tasksToDto([]*model.Task{task}, false, common.RoleAdminUser)[0]

	assert.Nil(t, adminView.AdminInfo)
	assert.Nil(t, adminView.RootInfo)
}

func TestTaskLogDTOReplacesLegacyVideoURLWithAvailabilityFlag(t *testing.T) {
	task := &model.Task{
		TaskID:     "task_legacy_video",
		Platform:   "jimeng",
		Action:     constant.TaskActionTextToVideo,
		Status:     model.TaskStatusSuccess,
		FailReason: "https://private-upstream.invalid/video.mp4?signature=secret",
	}

	view := tasksToDto([]*model.Task{task}, false, common.RoleCommonUser)[0]
	assert.True(t, view.LegacyVideoAvailable)
	assert.Empty(t, view.ResultURL)
	assert.Empty(t, view.FailReason)
	encoded, err := common.Marshal(view)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "private-upstream.invalid")
	assert.NotContains(t, string(encoded), "result_url")
	assert.Contains(t, string(encoded), "legacy_video_available")
}

func TestTaskLogDTOKeepsFailureReasonAndDoesNotMarkPluginTaskLegacy(t *testing.T) {
	failed := &model.Task{
		TaskID:     "task_failed",
		Platform:   "jimeng",
		Action:     constant.TaskActionTextToVideo,
		Status:     model.TaskStatusFailure,
		FailReason: "provider rejected the request",
	}
	failedView := tasksToDto([]*model.Task{failed}, false, common.RoleCommonUser)[0]
	assert.Equal(t, "provider rejected the request", failedView.FailReason)
	assert.False(t, failedView.LegacyVideoAvailable)

	pluginTask := &model.Task{
		TaskID:     "task_plugin_video",
		Platform:   "community-video",
		Action:     constant.TaskActionTextToVideo,
		Status:     model.TaskStatusSuccess,
		FailReason: "https://stale-upstream.invalid/plugin-video.mp4",
		PrivateData: model.TaskPrivateData{
			ResultURL: "https://private-upstream.invalid/plugin-video.mp4",
			Execution: &model.TaskExecutionSnapshot{
				TaskPlugin: &model.TaskPluginSnapshot{Key: "community-video"},
			},
		},
	}
	pluginView := tasksToDto([]*model.Task{pluginTask}, false, common.RoleCommonUser)[0]
	assert.False(t, pluginView.LegacyVideoAvailable)
	assert.Empty(t, pluginView.ResultURL)
	assert.Empty(t, pluginView.FailReason)
}

func TestTaskAndMidjourneyTenantIsolationSameID(t *testing.T) {
	originalDB := model.DB
	originalLOGDB := model.LOG_DB
	previousRedisEnabled := common.RedisEnabled
	common.RedisEnabled = false
	database, _ := openTaskDialectDatabase(t,
		&model.Tenant{}, &model.TenantMembership{}, &model.User{},
		&model.Channel{}, &model.Task{}, &model.Midjourney{}, &model.AuditLog{},
	)
	model.DB = database
	model.LOG_DB = database
	t.Cleanup(func() {
		model.DB = originalDB
		model.LOG_DB = originalLOGDB
		common.RedisEnabled = previousRedisEnabled
	})

	require.NoError(t, database.Create(&model.Tenant{ID: 1, Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, database.Create(&model.Tenant{ID: 2, Slug: "tenant-a", Name: "Tenant A", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, database.Create(&model.Tenant{ID: 3, Slug: "tenant-b", Name: "Tenant B", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, database.Create(&model.User{Id: 11, Username: "alice", Status: common.UserStatusEnabled, Role: common.RoleCommonUser, Group: "default"}).Error)
	require.NoError(t, database.Create(&model.TenantMembership{TenantID: 2, UserID: 11, Role: common.RoleCommonUser, Status: common.UserStatusEnabled}).Error)
	require.NoError(t, database.Create(&model.TenantMembership{TenantID: 3, UserID: 11, Role: common.RoleCommonUser, Status: common.UserStatusEnabled}).Error)

	require.NoError(t, database.Create(&model.Task{TenantID: 2, TaskID: "task_shared", Platform: constant.TaskPlatformSuno, UserId: 11, Status: model.TaskStatusInProgress, Progress: "25%"}).Error)
	require.NoError(t, database.Create(&model.Task{TenantID: 3, TaskID: "task_shared", Platform: constant.TaskPlatformSuno, UserId: 11, Status: model.TaskStatusSuccess, Progress: "100%"}).Error)

	require.NoError(t, database.Create(&model.Midjourney{TenantID: 2, MjId: "mj_shared", UserId: 11, Action: "IMAGINE", Status: "IN_PROGRESS", Progress: "40%"}).Error)
	require.NoError(t, database.Create(&model.Midjourney{TenantID: 3, MjId: "mj_shared", UserId: 11, Action: "UPSCALE", Status: "SUCCESS", Progress: "100%"}).Error)

	gin.SetMode(gin.TestMode)

	// GetTask in tenant A returns tenant A's task only.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/tasks/task_shared", nil)
	c.Params = gin.Params{{Key: "key", Value: "task_shared"}}
	c.Set("id", 11)
	c.Set("tenant_id", 2)
	GetTask(c)
	require.Equal(t, http.StatusOK, rec.Code)
	var bodyA map[string]any
	require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &bodyA))
	assert.Equal(t, "IN_PROGRESS", bodyA["status"])
	assert.Equal(t, "25%", bodyA["progress"])

	// GetTask in tenant B returns tenant B's task only.
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/tasks/task_shared", nil)
	c.Params = gin.Params{{Key: "key", Value: "task_shared"}}
	c.Set("id", 11)
	c.Set("tenant_id", 3)
	GetTask(c)
	require.Equal(t, http.StatusOK, rec.Code)
	var bodyB map[string]any
	require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &bodyB))
	assert.Equal(t, "SUCCESS", bodyB["status"])
	assert.Equal(t, "100%", bodyB["progress"])

	// Task and Midjourney lists isolate by tenant.
	itemsA := model.TaskGetAllUserTask(11, 0, 10, model.SyncTaskQueryParams{TenantID: 2})
	require.Len(t, itemsA, 1)
	assert.Equal(t, 2, itemsA[0].TenantID)

	mjItemsB := model.GetAllUserTask(11, 0, 10, model.TaskQueryParams{TenantID: 3})
	require.Len(t, mjItemsB, 1)
	assert.Equal(t, 3, mjItemsB[0].TenantID)
	assert.Equal(t, "UPSCALE", mjItemsB[0].Action)
}

func TestTaskArtifactAccessIsolationAndAdminAudit(t *testing.T) {
	originalDB := model.DB
	originalLOGDB := model.LOG_DB
	previousRedisEnabled := common.RedisEnabled
	previousSecret := common.CryptoSecret
	common.RedisEnabled = false
	common.CryptoSecret = "artifact-isolation-secret"
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(
		&model.Tenant{}, &model.TenantMembership{}, &model.User{},
		&model.Channel{}, &model.Task{}, &model.AuditLog{},
	))
	model.DB = database
	model.LOG_DB = database
	t.Cleanup(func() {
		model.DB = originalDB
		model.LOG_DB = originalLOGDB
		common.RedisEnabled = previousRedisEnabled
		common.CryptoSecret = previousSecret
	})

	require.NoError(t, database.Create(&model.Tenant{ID: 1, Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, database.Create(&model.Tenant{ID: 2, Slug: "tenant-a", Name: "Tenant A", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, database.Create(&model.User{Id: 11, Username: "owner", AffCode: "aff-11", Status: common.UserStatusEnabled, Role: common.RoleCommonUser, Group: "default"}).Error)
	require.NoError(t, database.Create(&model.User{Id: 12, Username: "admin-a", AffCode: "aff-12", Status: common.UserStatusEnabled, Role: common.RoleCommonUser, Group: "default"}).Error)
	require.NoError(t, database.Create(&model.TenantMembership{TenantID: 1, UserID: 11, Role: common.RoleCommonUser, Status: common.UserStatusEnabled}).Error)
	require.NoError(t, database.Create(&model.TenantMembership{TenantID: 2, UserID: 11, Role: common.RoleCommonUser, Status: common.UserStatusEnabled}).Error)
	require.NoError(t, database.Create(&model.TenantMembership{TenantID: 2, UserID: 12, Role: common.RoleAdminUser, Status: common.UserStatusEnabled}).Error)

	require.NoError(t, database.Create(&model.Task{TenantID: 1, TaskID: "task_default_only", Platform: constant.TaskPlatformSuno, UserId: 11, Status: model.TaskStatusSuccess}).Error)
	require.NoError(t, database.Create(&model.Task{TenantID: 2, TaskID: "task_shared_art", Platform: constant.TaskPlatformSuno, UserId: 11, Status: model.TaskStatusSuccess}).Error)
	require.NoError(t, database.Create(&model.Task{TenantID: 1, TaskID: "task_shared_art", Platform: constant.TaskPlatformSuno, UserId: 11, Status: model.TaskStatusSuccess}).Error)

	gin.SetMode(gin.TestMode)

	// 1. Legacy v1 capability works for unique default-tenant task, but is rejected for non-default tenant task.
	legacyCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	legacyCtx.Set(middleware.TaskArtifactAccessContextKey, true)
	legacyCtx.Set(middleware.TaskArtifactAccessTenantIDContextKey, 0)
	legacyCtx.Set(middleware.TaskArtifactAccessLegacyContextKey, true)
	task, exists, err := getTaskForArtifactRequest(legacyCtx, "task_default_only")
	require.NoError(t, err)
	require.True(t, exists)
	assert.Equal(t, 1, task.TenantID)

	// Non-unique across tenants fails closed for legacy v1.
	_, exists, err = getTaskForArtifactRequest(legacyCtx, "task_shared_art")
	require.NoError(t, err)
	assert.False(t, exists)

	// 2. Tenant-scoped v2 capability resolves tenant 2's task even with colliding task_id.
	v2Ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	v2Ctx.Set(middleware.TaskArtifactAccessContextKey, true)
	v2Ctx.Set(middleware.TaskArtifactAccessTenantIDContextKey, 2)
	v2Ctx.Set(middleware.TaskArtifactAccessLegacyContextKey, false)
	task, exists, err = getTaskForArtifactRequest(v2Ctx, "task_shared_art")
	require.NoError(t, err)
	require.True(t, exists)
	assert.Equal(t, 2, task.TenantID)

	// 3. Removing owner from tenant 2 revokes capability access for tenant 2's artifact.
	require.NoError(t, database.Model(&model.TenantMembership{}).Where("tenant_id = ? AND user_id = ?", 2, 11).Update("status", model.TenantMembershipRemoved).Error)
	_, exists, err = getTaskForArtifactRequest(v2Ctx, "task_shared_art")
	require.NoError(t, err)
	assert.False(t, exists)

	// 4. Tenant 2 admin inspecting owner's task records an audit log; tenant 1 cannot see tenant 2's task.
	adminCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	adminCtx.Request = httptest.NewRequest(http.MethodGet, "/api/task/task_shared_art/artifacts?tenant=tenant-a", nil)
	adminCtx.Set("id", 12)
	adminCtx.Set("tenant_id", 2)
	adminCtx.Set("role", common.RoleAdminUser)
	adminCtx.Set("token_id", 0)
	task, exists, err = getTaskForArtifactRequest(adminCtx, "task_shared_art")
	require.NoError(t, err)
	require.True(t, exists)
	assert.Equal(t, 2, task.TenantID)

	var auditCount int64
	require.NoError(t, database.Model(&model.AuditLog{}).
		Where("tenant_id = ? AND user_id = ? AND action = ?", 2, 12, "task.artifact.inspect").
		Count(&auditCount).Error)
	assert.Equal(t, int64(1), auditCount)

	// Ensure time import is used cleanly.
	assert.NotZero(t, time.Now().Unix())
}
