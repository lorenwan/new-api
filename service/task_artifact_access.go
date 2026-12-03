package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
)

const (
	TaskArtifactAccessQueryParameter = "access"
	taskArtifactAccessVersion        = "v1"
	taskArtifactAccessVersionV2      = "v2"
	taskArtifactAccessLength         = 43
	defaultTaskArtifactAccessTTL     = 7 * 24 * time.Hour
	maxTaskArtifactTaskIDLength      = 191
	maxTaskArtifactKeyLength         = 128
)

var ErrTaskArtifactAccessInvalid = errors.New("task artifact access is invalid")

func taskArtifactAccessMessage(taskID, artifactKey string) []byte {
	return []byte(taskArtifactAccessVersion + "\x00" + taskID + "\x00" + artifactKey)
}

func taskArtifactAccessMessageV2(tenantID int, expUnix int64, taskID, artifactKey string) []byte {
	return []byte(fmt.Sprintf("%s\x00%d\x00%d\x00%s\x00%s", taskArtifactAccessVersionV2, tenantID, expUnix, taskID, artifactKey))
}

// IssueTaskArtifactAccess creates a stable capability bound to exactly one
// public task ID and artifact key. It contains no user or upstream data.
func IssueTaskArtifactAccess(taskID, artifactKey string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	artifactKey = strings.TrimSpace(artifactKey)
	if taskID == "" || len(taskID) > maxTaskArtifactTaskIDLength ||
		artifactKey == "" || len(artifactKey) > maxTaskArtifactKeyLength ||
		common.CryptoSecret == "" {
		return "", ErrTaskArtifactAccessInvalid
	}

	mac := hmac.New(sha256.New, []byte(common.CryptoSecret))
	_, _ = mac.Write(taskArtifactAccessMessage(taskID, artifactKey))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// IssueTaskArtifactAccessForTenant creates a tenant-scoped, expiring capability
// bound to a single tenant, public task ID, and artifact key.
func IssueTaskArtifactAccessForTenant(tenantID int, taskID, artifactKey string) (string, error) {
	return issueTaskArtifactAccessForTenantAt(tenantID, taskID, artifactKey, time.Now().Add(defaultTaskArtifactAccessTTL).Unix())
}

func issueTaskArtifactAccessForTenantAt(tenantID int, taskID, artifactKey string, expUnix int64) (string, error) {
	taskID = strings.TrimSpace(taskID)
	artifactKey = strings.TrimSpace(artifactKey)
	if tenantID < 0 || expUnix <= 0 ||
		taskID == "" || len(taskID) > maxTaskArtifactTaskIDLength ||
		artifactKey == "" || len(artifactKey) > maxTaskArtifactKeyLength ||
		common.CryptoSecret == "" {
		return "", ErrTaskArtifactAccessInvalid
	}

	mac := hmac.New(sha256.New, []byte(common.CryptoSecret))
	_, _ = mac.Write(taskArtifactAccessMessageV2(tenantID, expUnix, taskID, artifactKey))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("%s.%d.%d.%s", taskArtifactAccessVersionV2, tenantID, expUnix, sig), nil
}

// VerifyTaskArtifactAccess verifies the route binding without reading task,
// user, or token state. Signature comparison is constant-time.
func VerifyTaskArtifactAccess(access, taskID, artifactKey string) bool {
	ok, _, _ := VerifyTaskArtifactAccessWithTenant(access, taskID, artifactKey, time.Now())
	return ok
}

// VerifyTaskArtifactAccessWithTenant verifies either a v2 tenant-scoped
// expiring capability or a legacy v1 default-tenant capability.
func VerifyTaskArtifactAccessWithTenant(access, taskID, artifactKey string, now time.Time) (bool, int, bool) {
	taskID = strings.TrimSpace(taskID)
	artifactKey = strings.TrimSpace(artifactKey)
	if taskID == "" || len(taskID) > maxTaskArtifactTaskIDLength ||
		artifactKey == "" || len(artifactKey) > maxTaskArtifactKeyLength ||
		common.CryptoSecret == "" {
		return false, 0, false
	}

	if strings.HasPrefix(access, taskArtifactAccessVersionV2+".") {
		parts := strings.Split(access, ".")
		if len(parts) != 4 || parts[0] != taskArtifactAccessVersionV2 || len(parts[3]) != taskArtifactAccessLength {
			return false, 0, false
		}
		tenantID, err := strconv.Atoi(parts[1])
		if err != nil || tenantID < 0 {
			return false, 0, false
		}
		expUnix, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || expUnix <= now.Unix() {
			return false, 0, false
		}
		actualSignature, err := base64.RawURLEncoding.Strict().DecodeString(parts[3])
		if err != nil || len(actualSignature) != sha256.Size {
			return false, 0, false
		}
		mac := hmac.New(sha256.New, []byte(common.CryptoSecret))
		_, _ = mac.Write(taskArtifactAccessMessageV2(tenantID, expUnix, taskID, artifactKey))
		if !hmac.Equal(actualSignature, mac.Sum(nil)) {
			return false, 0, false
		}
		return true, tenantID, false
	}

	if len(access) != taskArtifactAccessLength {
		return false, 0, false
	}
	actualSignature, err := base64.RawURLEncoding.Strict().DecodeString(access)
	if err != nil || len(actualSignature) != sha256.Size {
		return false, 0, false
	}

	mac := hmac.New(sha256.New, []byte(common.CryptoSecret))
	_, _ = mac.Write(taskArtifactAccessMessage(taskID, artifactKey))
	if !hmac.Equal(actualSignature, mac.Sum(nil)) {
		return false, 0, false
	}
	return true, 0, true
}

// ValidateTaskArtifactBaseURL validates configuration syntax only. It
// deliberately performs no DNS lookup or reachability probe.
func ValidateTaskArtifactBaseURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("task artifact base URL is empty")
	}
	if raw != trimmed {
		return errors.New("task artifact base URL must not contain surrounding whitespace")
	}
	raw = trimmed
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil {
		return errors.New("task artifact base URL is invalid")
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return errors.New("task artifact base URL must use http or https")
	}
	if parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" {
		return errors.New("task artifact base URL must contain a host and no userinfo")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("task artifact base URL must not contain a query or fragment")
	}
	return nil
}

// BuildTaskArtifactContentURL returns an absolute capability URL.
// TaskPublicAddress wins when configured; ServerAddress is the only fallback.
// Request Host headers are intentionally not involved.
func BuildTaskArtifactContentURL(taskID, artifactKey string) (string, error) {
	return BuildTaskArtifactContentURLForTenant(0, taskID, artifactKey)
}

// BuildTaskArtifactContentURLForTenant returns an absolute capability URL bound
// to the given tenant, task ID, artifact key, and default expiration.
func BuildTaskArtifactContentURLForTenant(tenantID int, taskID, artifactKey string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	artifactKey = strings.TrimSpace(artifactKey)
	if taskID == "" || len(taskID) > maxTaskArtifactTaskIDLength ||
		artifactKey == "" || len(artifactKey) > maxTaskArtifactKeyLength {
		return "", ErrTaskArtifactAccessInvalid
	}

	baseAddress := strings.TrimSpace(system_setting.TaskPublicAddress)
	if baseAddress == "" {
		baseAddress = strings.TrimSpace(system_setting.ServerAddress)
	}
	if err := ValidateTaskArtifactBaseURL(baseAddress); err != nil {
		return "", err
	}
	baseURL, err := url.Parse(baseAddress)
	if err != nil {
		return "", err
	}

	access, err := IssueTaskArtifactAccessForTenant(tenantID, taskID, artifactKey)
	if err != nil {
		return "", err
	}

	basePath := strings.TrimRight(baseURL.Path, "/")
	escapedBasePath := strings.TrimRight(baseURL.EscapedPath(), "/")
	suffixPath := fmt.Sprintf("/v1/tasks/%s/artifacts/%s/content", taskID, artifactKey)
	escapedSuffixPath := fmt.Sprintf(
		"/v1/tasks/%s/artifacts/%s/content",
		url.PathEscape(taskID),
		url.PathEscape(artifactKey),
	)
	baseURL.Path = basePath + suffixPath
	baseURL.RawPath = escapedBasePath + escapedSuffixPath
	query := baseURL.Query()
	query.Set(TaskArtifactAccessQueryParameter, access)
	baseURL.RawQuery = query.Encode()
	return baseURL.String(), nil
}
