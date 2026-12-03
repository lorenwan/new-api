package authz

import (
	"fmt"
	"slices"

	"github.com/QuantumNous/new-api/model"
)

import "github.com/casbin/casbin/v2"

// Can reports whether the subject may perform the permission. A superuser role
// short-circuits to allow. Otherwise a per-user override wins, then the union of
// the subject's role baselines applies.
func Can(userID int, systemRole int, permission Permission) bool {
	return canForSubject(UserSubject(userID), userID, systemRole, permission)
}

// CanInTenant resolves the permission for acting inside one tenant. An
// explicit per-user override decides first, then the tenant's own override,
// then the role baseline; a deny at any level wins over an allow, so a
// platform-level revocation stays effective inside every tenant.
func CanInTenant(tenantID, userID, systemRole int, permission Permission) bool {
	roles := resolveSubjectRoles(userID, systemRole)
	if slices.ContainsFunc(roles, isSuperuserRole) {
		return true
	}
	if len(roles) == 0 || !isKnownPermission(permission) {
		return false
	}
	e := currentEnforcer()
	if e == nil {
		return false
	}
	overrides, err := tenantOverrides(TenantUserSubject(tenantID, userID), &permission)
	if err != nil {
		return false
	}
	return inTenantEffectAllows(e, userID, roles, overrides, permission)
}

// inTenantEffectAllows is the single composition of one permission inside a
// tenant: a global deny wins, then the tenant's own override decides, then a
// global allow, then the role baseline. CanInTenant and TenantCapabilities
// share it so the displayed matrix cannot drift from the enforced verdict.
func inTenantEffectAllows(e *casbin.SyncedEnforcer, userID int, roles []string, overrides PermissionsMap, permission Permission) bool {
	globalEffect, hasGlobal := explicitSubjectEffect(e, UserSubject(userID), permission)
	if hasGlobal && globalEffect == EffectDeny {
		return false
	}
	if actions, ok := overrides[permission.Resource]; ok {
		if allowed, set := actions[permission.Action]; set {
			return allowed
		}
	}
	if hasGlobal {
		return globalEffect == EffectAllow
	}
	for _, role := range roles {
		if roleBaselineAllows(e, role, permission) {
			return true
		}
	}
	return false
}

func canForSubject(subject string, userID, systemRole int, permission Permission) bool {
	roles := resolveSubjectRoles(userID, systemRole)
	if len(roles) == 0 {
		return false
	}
	if slices.ContainsFunc(roles, isSuperuserRole) {
		return true
	}
	if !isKnownPermission(permission) {
		return false
	}

	e := currentEnforcer()
	if e == nil {
		return false
	}
	if effect, ok := explicitSubjectEffect(e, subject, permission); ok {
		return effect == EffectAllow
	}
	for _, role := range roles {
		if roleBaselineAllows(e, role, permission) {
			return true
		}
	}
	return false
}

// Capabilities returns the full resource/action matrix the subject is allowed.
func Capabilities(userID int, systemRole int) PermissionsMap {
	return capabilitiesForSubject(UserSubject(userID), userID, systemRole)
}

// TenantCapabilities returns the permissions applicable to one tenant.
func TenantCapabilities(tenantID, userID, systemRole int) PermissionsMap {
	roles := resolveSubjectRoles(userID, systemRole)
	var overrides PermissionsMap
	var err error
	if !slices.ContainsFunc(roles, isSuperuserRole) {
		overrides, err = tenantOverrides(TenantUserSubject(tenantID, userID), nil)
	}
	result := make(PermissionsMap, len(registry))
	e := currentEnforcer()
	for _, resource := range registry {
		actions := make(map[string]bool, len(resource.Actions))
		for _, action := range resource.Actions {
			allowed := slices.ContainsFunc(roles, isSuperuserRole)
			if !allowed && err == nil && e != nil {
				allowed = inTenantEffectAllows(e, userID, roles, overrides, Permission{
					Resource: resource.Resource,
					Action:   action.Action,
				})
			}
			actions[action.Action] = allowed
		}
		result[resource.Resource] = actions
	}
	return result
}

func capabilitiesForSubject(subject string, userID, systemRole int) PermissionsMap {
	result := make(PermissionsMap, len(registry))
	for _, resource := range registry {
		actions := make(map[string]bool, len(resource.Actions))
		for _, action := range resource.Actions {
			actions[action.Action] = canForSubject(subject, userID, systemRole, Permission{
				Resource: resource.Resource,
				Action:   action.Action,
			})
		}
		result[resource.Resource] = actions
	}
	return result
}

func roleBaselineAllows(e *casbin.SyncedEnforcer, roleKey string, permission Permission) bool {
	effect, ok := explicitSubjectEffect(e, RoleSubject(roleKey), permission)
	return ok && effect == EffectAllow
}

func explicitSubjectEffect(e *casbin.SyncedEnforcer, subject string, permission Permission) (string, bool) {
	policies, err := e.GetFilteredPolicy(0, subject, permission.Resource, permission.Action)
	if err != nil {
		return "", false
	}
	hasAllow := false
	for _, policy := range policies {
		switch policyEffect(policy) {
		case EffectDeny:
			return EffectDeny, true
		case EffectAllow:
			hasAllow = true
		}
	}
	if hasAllow {
		return EffectAllow, true
	}
	return "", false
}

func policyEffect(policy []string) string {
	if len(policy) < 4 || policy[3] == "" {
		return EffectAllow
	}
	return policy[3]
}

// tenantOverrides reads the durable policy so a removed grant cannot survive on
// another node after a member is removed and rejoined.
func tenantOverrides(subject string, permission *Permission) (PermissionsMap, error) {
	e := currentEnforcer()
	if e == nil {
		return nil, fmt.Errorf("authz enforcer is not initialized")
	}
	adapter, ok := e.GetAdapter().(*gormAdapter)
	if !ok {
		return nil, fmt.Errorf("authz adapter is unavailable")
	}
	query := adapter.db.Where("ptype = ? AND v0 = ?", "p", subject)
	if permission != nil {
		query = query.Where("v1 = ? AND v2 = ?", permission.Resource, permission.Action)
	}
	var rules []model.CasbinRule
	if err := query.Find(&rules).Error; err != nil {
		return nil, err
	}
	result := PermissionsMap{}
	for _, rule := range rules {
		p := Permission{Resource: rule.V1, Action: rule.V2}
		if !isKnownPermission(p) {
			continue
		}
		if result[p.Resource] == nil {
			result[p.Resource] = map[string]bool{}
		}
		allowed := (rule.V3 == "" || rule.V3 == EffectAllow) && (rule.V4 == "" || rule.V4 == "all") && rule.V5 == ""
		if previous, exists := result[p.Resource][p.Action]; !exists || previous {
			result[p.Resource][p.Action] = allowed
		}
	}
	return result, nil
}
