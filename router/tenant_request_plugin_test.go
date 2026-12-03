package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func TestTenantRequestPluginsDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			setupRelayRouterTestDB(t)
			if dialect != "sqlite" {
				dsn := os.Getenv("TEST_" + strings.ToUpper(dialect) + "_DSN")
				if dsn == "" {
					t.Skip("TEST_" + strings.ToUpper(dialect) + "_DSN is not set")
				}
				var driver gorm.Dialector = mysql.Open(dsn)
				if dialect == "postgres" {
					driver = postgres.Open(dsn)
				}
				db, err := gorm.Open(driver, &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
				require.NoError(t, err)
				original, err := model.DB.DB()
				require.NoError(t, err)
				require.NoError(t, original.Close())
				model.DB, model.LOG_DB = db, db
				if dialect == "mysql" {
					common.SetDatabaseTypes(common.DatabaseTypeMySQL, common.DatabaseTypeMySQL)
				} else {
					common.SetDatabaseTypes(common.DatabaseTypePostgreSQL, common.DatabaseTypePostgreSQL)
				}
				model.InitColumnVars()
			}
			require.NoError(t, model.DB.AutoMigrate(&model.User{}, &model.Token{}, &model.Ability{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}, &model.TenantOption{}, &model.Option{}, &model.Channel{}, &model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.SystemTask{}, &model.CasbinRule{}, &model.AuthzRole{}))
			require.NoError(t, i18n.Init())
			require.NoError(t, authz.Init(model.DB))
			plugin, err := jsplugin.DefaultRegistry.Register(`export const meta = {apiVersion:1,key:"rp-tenant-test",name:"Tenant test",version:"1.0.0",author:{name:"Test"},configSchema:{type:"object",properties:{marker:{type:"string",title:"Marker"},credential:{type:"string",title:"Credential"}}}};
export function ingress(ctx) { return {action:"continue",effects:[{type:"json.patch",ops:[{op:"add",path:"/instructions",value:ctx.config.marker}]}]}; }
export function report() {}`, jsplugin.Options{})
			require.NoError(t, err)
			t.Cleanup(func() { _ = jsplugin.DefaultRegistry.Unregister(plugin.Meta.Key) })
			t.Cleanup(func() {
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: "[]"}))
			})
			tenants := []model.Tenant{{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}, {Slug: "alpha", Name: "Alpha", Status: common.UserStatusEnabled}, {Slug: "beta", Name: "Beta", Status: common.UserStatusEnabled}}
			for i := range tenants {
				require.NoError(t, model.DB.Create(&tenants[i]).Error)
			}
			user := model.User{Username: "plugin-root", AffCode: "pr", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1}
			require.NoError(t, model.DB.Create(&user).Error)
			for _, tenant := range tenants[1:] {
				require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenant.ID, UserID: user.Id, Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default"}).Error)
			}
			auth := authBearerForUser(t, user.Id)
			engine := gin.New()
			SetApiRouter(engine)
			require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: `[{"id":"platform-default","name":"Default","plugin":"rp-tenant-test","enabled":true,"global":true,"config":{"marker":"default"}}]`}))
			initial, err := model.GetTenantRequestPluginInstances(tenants[2].ID)
			require.NoError(t, err)
			assert.Empty(t, initial)
			for _, tenant := range tenants[1:] {
				body := fmt.Sprintf(`{"instances":[{"id":"same-id","name":"Policy","plugin":"rp-tenant-test","enabled":true,"global":true,"config":{"marker":%q,"credential":%q}}]}`, tenant.Slug, tenant.Slug+"-secret")
				response := doJSONRequest(t, engine, http.MethodPut, "/api/request_plugin/instances?tenant="+tenant.Slug, auth, body)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				assert.Contains(t, response.Body.String(), `"success":true`)
			}
			for _, tenant := range tenants[1:] {
				response := doJSONRequest(t, engine, http.MethodGet, "/api/request_plugin/instances?tenant="+tenant.Slug, auth, "")
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				assert.Contains(t, response.Body.String(), tenant.Slug+"-secret")
				other := "alpha"
				if tenant.Slug == "alpha" {
					other = "beta"
				}
				assert.NotContains(t, response.Body.String(), other+"-secret")
				response = doJSONRequest(t, engine, http.MethodPost, "/api/request_plugin/dry_run?tenant="+tenant.Slug, auth, `{"format":"openai","model":"gpt","body":{"model":"gpt","messages":[]}}`)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				assert.Contains(t, response.Body.String(), `"instructions":"`+tenant.Slug+`"`)
				for _, entry := range []string{"http", "submit", "socket", "realtime"} {
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt","messages":[]}`))
					c.Request.Header.Set("Content-Type", "application/json")
					c.Set("tenant_id", tenant.ID)
					common.SetContextKey(c, constant.ContextKeyOriginalModel, "gpt")
					switch entry {
					case "http":
						_, _, apiErr := requestplugin.Ingress(c, types.RelayFormatOpenAI)
						require.Nil(t, apiErr)
					case "submit":
						_, _, _, apiErr := requestplugin.SubmitIngress(c, types.RelayFormatTask, "gpt")
						require.Nil(t, apiErr)
						snapshot := requestplugin.TaskReport(c, &relaycommon.RelayInfo{OriginModelName: "gpt", RelayFormat: types.RelayFormatTask})
						require.NotNil(t, snapshot)
						assert.Equal(t, tenant.ID, snapshot.TenantID)
					case "socket":
						_, _, _, apiErr := requestplugin.SocketIngress(c, types.RelayFormatOpenAIResponses)
						require.Nil(t, apiErr)
					case "realtime":
						require.Nil(t, requestplugin.StartRealtime(c))
						realtime := requestplugin.NewRealtime(c, &relaycommon.RelayInfo{OriginModelName: "gpt", RelayFormat: types.RelayFormatOpenAIRealtime}, func([]byte) {}, func([]byte) {})
						require.NotNil(t, realtime)
						patched, dropped := realtime.ClientEvent("session.update", []byte(`{"type":"session.update","session":{"instructions":"original"}}`))
						require.False(t, dropped)
						assert.Contains(t, string(patched), `"instructions":"`+tenant.Slug+`"`)
						continue
					}
					storage, err := common.GetBodyStorage(c)
					require.NoError(t, err)
					body, err := storage.Bytes()
					require.NoError(t, err)
					assert.Contains(t, string(body), `"instructions":"`+tenant.Slug+`"`, entry)
				}
			}
			channels := []model.Channel{{TenantID: tenants[1].ID, Name: "A", Type: 1, Key: "a"}, {TenantID: tenants[2].ID, Name: "B", Type: 1, Key: "b"}}
			for i := range channels {
				require.NoError(t, model.DB.Create(&channels[i]).Error)
			}
			// Ordered tenant instances bind only to the owning tenant's channels.
			response := doJSONRequest(t, engine, http.MethodPut, "/api/request_plugin/instances?tenant=alpha", auth, `{"instances":[{"id":"alpha-only","name":"First","plugin":"rp-tenant-test","enabled":true,"global":true,"config":{"marker":"first"}},{"id":"same-id","name":"Second","plugin":"rp-tenant-test","enabled":true,"global":true,"config":{"marker":"second"}}]}`)
			require.Contains(t, response.Body.String(), `"success":true`)
			ordered, err := model.GetTenantRequestPluginInstances(tenants[1].ID)
			require.NoError(t, err)
			require.Len(t, ordered, 2)
			assert.Equal(t, "alpha-only", ordered[0].ID)
			assert.Equal(t, "same-id", ordered[1].ID)
			response = doJSONRequest(t, engine, http.MethodPost, "/api/request_plugin/dry_run?tenant=alpha", auth, `{"format":"openai","model":"gpt","body":{"model":"gpt"}}`)
			assert.Contains(t, response.Body.String(), `"instructions":"second"`)
			for i, tenant := range tenants[1:] {
				setting, err := common.Marshal(map[string]any{"request_plugins": []string{"alpha-only"}})
				require.NoError(t, err)
				body, err := common.Marshal(map[string]any{"id": channels[i].Id, "type": 1, "name": tenant.Slug, "key": "test", "models": "gpt", "group": "default", "setting": string(setting), "tenant_id": tenants[1].ID})
				require.NoError(t, err)
				response = doJSONRequest(t, engine, http.MethodPut, "/api/channel/?tenant="+tenant.Slug, auth, string(body))
				if i == 0 {
					assert.Contains(t, response.Body.String(), `"success":true`)
				} else {
					assert.Contains(t, response.Body.String(), `"success":false`)
				}
			}
			response = doJSONRequest(t, engine, http.MethodPost, "/api/request_plugin/dry_run?tenant=alpha", auth, fmt.Sprintf(`{"format":"openai","model":"gpt","channel_id":%d,"body":{}}`, channels[1].Id))
			assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			response = doJSONRequest(t, engine, http.MethodPut, "/api/option/?tenant=alpha", auth, `{"key":"request_plugin_setting.instances","value":"[]"}`)
			assert.Contains(t, response.Body.String(), `"success":false`)
			response = doJSONRequest(t, engine, http.MethodGet, "/api/plugin/task?tenant=alpha", auth, "")
			assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			response = doJSONRequest(t, engine, http.MethodGet, "/api/request_plugin/instances?tenant=missing", auth, "")
			assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			// Copying a channel with bound request plugins succeeds for tenant root, and requires task_plugin.bind for admins.
			response = doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/channel/copy/%d?tenant=alpha", channels[0].Id), auth, "")
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Contains(t, response.Body.String(), `"success":true`)
			// An explicitly authorized admin can bind instances but cannot retrieve credentials or edit the list.
			require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
				return authz.SetTenantUserPermissionsInTx(tx, tenants[1].ID, user.Id, authz.PermissionsMap{authz.ResourceTaskPlugin: {authz.ActionBind: true}})
			}))
			require.NoError(t, authz.ReloadPolicy())
			require.NoError(t, model.DB.Model(&model.TenantMembership{}).Where("tenant_id = ? AND user_id = ?", tenants[1].ID, user.Id).Update("role", common.RoleAdminUser).Error)
			response = doJSONRequest(t, engine, http.MethodGet, "/api/request_plugin/instances?tenant=alpha", auth, "")
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Contains(t, response.Body.String(), `"config":null`)
			response = doJSONRequest(t, engine, http.MethodPut, "/api/request_plugin/instances?tenant=alpha", auth, `{"instances":[]}`)
			assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
				return authz.SetTenantUserPermissionsInTx(tx, tenants[1].ID, user.Id, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionSensitiveWrite: true, authz.ActionRead: true}, authz.ResourceTaskPlugin: {authz.ActionBind: false}})
			}))
			require.NoError(t, authz.ReloadPolicy())
			response = doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/channel/copy/%d?tenant=alpha", channels[0].Id), auth, "")
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Contains(t, response.Body.String(), `"success":false`)
			assert.Contains(t, response.Body.String(), "task_plugin.bind")
			// MySQL's previous TEXT column must widen without losing existing values.
			legacy := struct {
				TenantID int    `gorm:"primaryKey"`
				Key      string `gorm:"primaryKey;size:190"`
				Value    string `gorm:"type:text"`
			}{TenantID: tenants[2].ID, Key: "Notice", Value: "kept"}
			require.NoError(t, model.DB.Table("legacy_plugin_tenant_options").AutoMigrate(&legacy))
			require.NoError(t, model.DB.Table("legacy_plugin_tenant_options").Create(&legacy).Error)
			for range 2 {
				require.NoError(t, model.DB.Table("legacy_plugin_tenant_options").AutoMigrate(&model.TenantOption{}))
			}
			var upgraded model.TenantOption
			require.NoError(t, model.DB.Table("legacy_plugin_tenant_options").First(&upgraded).Error)
			assert.Equal(t, "kept", upgraded.Value)
			payload := strings.Repeat("x", 70<<10)
			upgraded.Key = "large"
			upgraded.Value = payload
			require.NoError(t, model.DB.Table("legacy_plugin_tenant_options").Create(&upgraded).Error)
			largeBody, err := common.Marshal(map[string]any{"instances": []map[string]any{{"id": "same-id", "name": "Policy", "plugin": "rp-tenant-test", "enabled": true, "global": true, "config": map[string]any{"marker": "beta", "credential": "beta-secret" + payload}}}})
			require.NoError(t, err)
			response = doJSONRequest(t, engine, http.MethodPut, "/api/request_plugin/instances?tenant=beta", auth, string(largeBody))
			require.Contains(t, response.Body.String(), `"success":true`)
			// Reopening the existing schema keeps tenant data and migration is idempotent.
			for range 2 {
				require.NoError(t, model.DB.AutoMigrate(&model.TenantOption{}))
			}
			saved, err := model.GetTenantRequestPluginInstances(tenants[2].ID)
			require.NoError(t, err)
			require.Len(t, saved, 1)
			assert.Contains(t, string(saved[0].Config), "beta-secret")
			defaults, err := model.GetTenantRequestPluginInstances(tenants[0].ID)
			require.NoError(t, err)
			require.Len(t, defaults, 1)
			assert.Equal(t, "platform-default", defaults[0].ID)
			// Updating ?tenant=default syncs both TenantOption and runtime default instances without affecting other tenants.
			require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[0].ID, UserID: user.Id, Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default"}).Error)
			response = doJSONRequest(t, engine, http.MethodPut, "/api/request_plugin/instances?tenant=default", auth, `{"instances":[{"id":"default-updated","name":"Default Updated","plugin":"rp-tenant-test","enabled":true,"global":true,"config":{"marker":"default-v2"}}]}`)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Contains(t, response.Body.String(), `"success":true`)
			defaultsAfter, err := model.GetTenantRequestPluginInstances(tenants[0].ID)
			require.NoError(t, err)
			require.Len(t, defaultsAfter, 1)
			assert.Equal(t, "default-updated", defaultsAfter[0].ID)
			betaAfter, err := model.GetTenantRequestPluginInstances(tenants[2].ID)
			require.NoError(t, err)
			require.Len(t, betaAfter, 1)
			assert.Equal(t, "same-id", betaAfter[0].ID)
		})
	}
}
