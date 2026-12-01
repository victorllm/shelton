// Package hub imports skills from URLs, GitHub repositories and the embedded
// official catalog. Every import is staged in skills/.hub/quarantine, scanned,
// hashed and only then moved into the writable skills directory. The import is
// recorded in skills/.hub/lock.json (reproducible content hash) and
// skills/.hub/audit.log (append-only JSONL).
package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"shelton/internal/skill"
	officialskills "shelton/skills"
)

const (
	// ScannerVersion is recorded in lock.json so a later re-scan can tell which
	// scanner produced a verdict.
	ScannerVersion = "shelton-skill-scan-1"

	defaultGitHubBaseURL = "https://codeload.github.com"
	defaultHTTPTimeout   = 60 * time.Second

	// Hub-specific codes extend the skill error vocabulary for events that the
	// skill manager itself never produces.
	CodeInvalidInput skill.ErrorCode = "invalid_input"
	CodeCanceled     skill.ErrorCode = "canceled"
	CodeUnavailable  skill.ErrorCode = "unavailable"
)

var (
	githubNamePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	pathSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	refPattern         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
)

type sourceKind string

const (
	sourceURL      sourceKind = "url"
	sourceGitHub   sourceKind = "github"
	sourceOfficial sourceKind = "official"
)

// Options configures an Installer.
type Options struct {
	// SkillsDir is the writable profile skills directory.
	SkillsDir string
	// ExternalDirs are additional read-only roots used for name conflict checks.
	ExternalDirs []string
	// HTTPClient overrides the default client (30s timeout, redirect checks).
	HTTPClient *http.Client
	// GitHubBaseURL overrides https://codeload.github.com in tests.
	GitHubBaseURL string
	// OfficialFS overrides the embedded official catalog in tests.
	OfficialFS fs.FS
	// AllowPrivateHosts disables SSRF address filtering. Tests that fetch from
	// loopback servers must set it; production callers must not.
	AllowPrivateHosts bool
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Installer performs hub imports against one skills directory.
type Installer struct {
	skillsDir    string
	externalDirs []string
	httpClient   *http.Client
	githubBase   string
	officialFS   fs.FS
	now          func() time.Time

	hubDir        string
	quarantineDir string
	lockPath      string
	auditPath     string
}

// New creates an Installer and prepares skills/.hub.
func New(options Options) (*Installer, error) {
	skillsDir := strings.TrimSpace(options.SkillsDir)
	if skillsDir == "" {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "skills directory is empty"}
	}
	absolute, err := filepath.Abs(skillsDir)
	if err != nil {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "resolve skills directory", Err: err}
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, &Error{Code: skill.CodeIO, Message: "create skills directory", Err: err}
	}
	hubDir := filepath.Join(absolute, ".hub")
	quarantineDir := filepath.Join(hubDir, "quarantine")
	for _, dir := range []string{hubDir, quarantineDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, &Error{Code: skill.CodeIO, Message: "create hub directory", Err: err}
		}
	}

	client := options.HTTPClient
	if client == nil {
		client = newHTTPClient(options.AllowPrivateHosts)
	}
	githubBase := strings.TrimSpace(options.GitHubBaseURL)
	if githubBase == "" {
		githubBase = defaultGitHubBaseURL
	}
	githubBase = strings.TrimRight(githubBase, "/")
	if parsed, err := url.Parse(githubBase); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "GitHub base URL must be http(s)"}
	}
	officialFS := options.OfficialFS
	if officialFS == nil {
		officialFS = officialskills.Files
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	external := make([]string, 0, len(options.ExternalDirs))
	for _, dir := range options.ExternalDirs {
		if dir = strings.TrimSpace(dir); dir != "" {
			external = append(external, dir)
		}
	}
	return &Installer{
		skillsDir:     absolute,
		externalDirs:  external,
		httpClient:    client,
		githubBase:    githubBase,
		officialFS:    officialFS,
		now:           now,
		hubDir:        hubDir,
		quarantineDir: quarantineDir,
		lockPath:      filepath.Join(hubDir, "lock.json"),
		auditPath:     filepath.Join(hubDir, "audit.log"),
	}, nil
}

// newHTTPClient builds the hub HTTP client. The default client refuses to
// connect to loopback, private, link-local, multicast and unspecified
// addresses at dial time, so redirects and DNS rebinding cannot reach internal
// services. Tests that use loopback servers set AllowPrivateHosts.
func newHTTPClient(allowPrivate bool) *http.Client {
	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("redirect to unsupported scheme %q", req.URL.Scheme)
		}
		return nil
	}
	if allowPrivate {
		return &http.Client{Timeout: defaultHTTPTimeout, CheckRedirect: checkRedirect}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, candidate := range addresses {
			if blockedAddress(candidate.IP) {
				return nil, fmt.Errorf("refusing to connect to private address %s", candidate.IP)
			}
			connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(candidate.IP.String(), port))
			if err == nil {
				return connection, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no addresses found for %s", host)
		}
		return nil, lastErr
	}
	return &http.Client{Timeout: defaultHTTPTimeout, Transport: transport, CheckRedirect: checkRedirect}
}

func blockedAddress(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified()
}

// SkillsDir returns the resolved writable skills directory.
func (i *Installer) SkillsDir() string { return i.skillsDir }

// Error is a hub failure with a skill error code and the quarantine directory
// that was preserved for inspection.
type Error struct {
	Code       skill.ErrorCode
	Message    string
	Quarantine string
	Err        error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	message := string(e.Code)
	if e.Message != "" {
		message += ": " + e.Message
	}
	if e.Err != nil {
		message += ": " + e.Err.Error()
	}
	if e.Quarantine != "" {
		message += " (quarantine: " + e.Quarantine + ")"
	}
	return message
}

func (e *Error) Unwrap() error { return e.Err }

// CodeOf returns the skill error code carried by a hub or skill error.
func CodeOf(err error) skill.ErrorCode {
	var hubErr *Error
	if errors.As(err, &hubErr) {
		return hubErr.Code
	}
	return skill.CodeOf(err)
}

// InstallRequest is one hub import.
type InstallRequest struct {
	// Source accepts https://.../SKILL.md, github:owner/repo/path[@ref],
	// owner/repo/path[@ref], or official/<name>.
	Source string
	// Ref overrides an @ref suffix for GitHub sources.
	Ref string
	// Category overrides the frontmatter metadata.shelton.category.
	Category string
	// Force replaces an existing local skill with the same name.
	Force bool
}

// InstallResult describes a completed import.
type InstallResult struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Source    string   `json:"source"`
	Kind      string   `json:"kind"`
	SHA256    string   `json:"sha256"`
	Files     []string `json:"files"`
	Missing   []string `json:"missing_references,omitempty"`
	ScanClean bool     `json:"scan_clean"`
}

// Install imports one skill. On failure the quarantine directory is preserved
// and the returned error names it; on success it is removed.
func (i *Installer) Install(ctx context.Context, request InstallRequest) (InstallResult, error) {
	if ctx == nil {
		return InstallResult{}, &Error{Code: CodeInvalidInput, Message: "context is nil"}
	}
	if err := ctx.Err(); err != nil {
		return InstallResult{}, &Error{Code: CodeCanceled, Message: "install canceled", Err: err}
	}
	spec, err := parseSource(request.Source, request.Ref)
	if err != nil {
		return InstallResult{}, err
	}
	if err := i.auditStarted(spec); err != nil {
		return InstallResult{}, err
	}
	id, err := quarantineID(i.now())
	if err != nil {
		return InstallResult{}, &Error{Code: skill.CodeIO, Message: "create quarantine id", Err: err}
	}
	quarantine := filepath.Join(i.quarantineDir, id)
	if err := os.Mkdir(quarantine, 0o700); err != nil {
		return InstallResult{}, &Error{Code: skill.CodeIO, Message: "create quarantine directory", Err: err}
	}

	if err := i.fetch(ctx, spec, quarantine); err != nil {
		i.auditRejected(spec, err, quarantine)
		return InstallResult{}, &Error{
			Code:       CodeOf(err),
			Message:    "import failed: " + err.Error(),
			Quarantine: quarantine,
			Err:        err,
		}
	}
	result, err := i.installQuarantined(ctx, spec, request, quarantine)
	if err != nil {
		i.auditRejected(spec, err, quarantine)
		return InstallResult{}, &Error{
			Code:       CodeOf(err),
			Message:    "import rejected: " + err.Error(),
			Quarantine: quarantine,
			Err:        err,
		}
	}
	if err := os.RemoveAll(quarantine); err != nil {
		return result, &Error{Code: skill.CodeIO, Message: "remove quarantine directory", Err: err}
	}
	return result, nil
}

func quarantineID(now time.Time) (string, error) {
	buffer := make([]byte, 6)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return now.UTC().Format("20060102T150405") + "-" + hex.EncodeToString(buffer), nil
}

// sourceSpec is the normalized form of one install identifier.
type sourceSpec struct {
	Kind sourceKind
	Raw  string

	URL string

	Owner string
	Repo  string
	Path  string
	Ref   string

	OfficialPath string
	OfficialName string
}

func parseSource(raw, refFlag string) (sourceSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "install source is required"}
	}
	if len(raw) > 2048 {
		return sourceSpec{}, &Error{Code: skill.CodeLimitExceeded, Message: "install source is too long"}
	}
	for _, char := range raw {
		if char < 0x20 || char == 0x7f {
			return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "install source contains control characters"}
		}
	}
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "official:") || strings.HasPrefix(lower, "official/"):
		if strings.TrimSpace(refFlag) != "" {
			return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "--ref applies only to GitHub sources"}
		}
		return parseOfficialSource(raw)
	case strings.HasPrefix(lower, "github:"):
		return parseGitHubSource(raw[len("github:"):], refFlag)
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		parsed, err := url.Parse(raw)
		if err != nil {
			return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "install URL is invalid", Err: err}
		}
		if parsed.User != nil {
			return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "install URL must not contain credentials"}
		}
		if parsed.Host == "" {
			return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "install URL has no host"}
		}
		if strings.EqualFold(parsed.Hostname(), "github.com") {
			return parseGitHubURL(parsed, refFlag)
		}
		if strings.TrimSpace(refFlag) != "" {
			return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "--ref applies only to GitHub sources"}
		}
		if !strings.EqualFold(filepath.Ext(parsed.Path), ".md") {
			return sourceSpec{}, &Error{
				Code:    CodeInvalidInput,
				Message: "URL imports must point at a single .md SKILL.md document",
			}
		}
		parsed.Fragment = ""
		return sourceSpec{Kind: sourceURL, Raw: raw, URL: parsed.String()}, nil
	default:
		if strings.Count(raw, "/") < 1 {
			return sourceSpec{}, &Error{
				Code:    CodeInvalidInput,
				Message: "source must be an https URL, github:owner/repo/path, owner/repo/path or official/<name>",
			}
		}
		return parseGitHubSource(raw, refFlag)
	}
}

func parseGitHubSource(raw, refFlag string) (sourceSpec, error) {
	raw = strings.Trim(strings.TrimSpace(raw), "/")
	if raw == "" {
		return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "GitHub source is empty"}
	}
	ref := ""
	if at := strings.LastIndex(raw, "@"); at >= 0 {
		ref = raw[at+1:]
		raw = raw[:at]
	}
	if strings.TrimSpace(refFlag) != "" {
		ref = refFlag
	}
	if ref == "" {
		ref = "HEAD"
	}
	if err := validateRef(ref); err != nil {
		return sourceSpec{}, err
	}
	parts := strings.Split(raw, "/")
	if len(parts) < 2 || !githubNamePattern.MatchString(parts[0]) || !githubNamePattern.MatchString(parts[1]) {
		return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "GitHub source must start with owner/repo"}
	}
	pathParts := parts[2:]
	if len(pathParts) > 0 && strings.EqualFold(pathParts[len(pathParts)-1], "SKILL.md") {
		pathParts = pathParts[:len(pathParts)-1]
	}
	if err := validatePathParts(pathParts); err != nil {
		return sourceSpec{}, err
	}
	return sourceSpec{
		Kind:  sourceGitHub,
		Raw:   "github:" + parts[0] + "/" + parts[1] + joinPath(pathParts) + "@" + ref,
		Owner: parts[0],
		Repo:  parts[1],
		Path:  strings.Join(pathParts, "/"),
		Ref:   ref,
	}, nil
}

func parseGitHubURL(parsed *url.URL, refFlag string) (sourceSpec, error) {
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || !githubNamePattern.MatchString(parts[0]) || !githubNamePattern.MatchString(parts[1]) {
		return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "GitHub URL must name an owner/repo"}
	}
	owner, repo := parts[0], parts[1]
	rest := parts[2:]
	if len(rest) == 0 {
		if strings.TrimSpace(refFlag) != "" {
			return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "GitHub URL without a tree path cannot use --ref"}
		}
		return sourceSpec{
			Kind:  sourceGitHub,
			Raw:   "github:" + owner + "/" + repo + "@HEAD",
			Owner: owner,
			Repo:  repo,
			Ref:   "HEAD",
		}, nil
	}
	if len(rest) < 3 || (rest[0] != "tree" && rest[0] != "blob") {
		return sourceSpec{}, &Error{
			Code:    CodeInvalidInput,
			Message: "GitHub URL must use /tree/<ref>/<path> or /blob/<ref>/<path>",
		}
	}
	ref := rest[1]
	if strings.TrimSpace(refFlag) != "" {
		ref = refFlag
	}
	if err := validateRef(ref); err != nil {
		return sourceSpec{}, err
	}
	pathParts := rest[2:]
	if len(pathParts) > 0 && strings.EqualFold(pathParts[len(pathParts)-1], "SKILL.md") {
		pathParts = pathParts[:len(pathParts)-1]
	}
	if err := validatePathParts(pathParts); err != nil {
		return sourceSpec{}, err
	}
	return sourceSpec{
		Kind:  sourceGitHub,
		Raw:   "github:" + owner + "/" + repo + joinPath(pathParts) + "@" + ref,
		Owner: owner,
		Repo:  repo,
		Path:  strings.Join(pathParts, "/"),
		Ref:   ref,
	}, nil
}

func parseOfficialSource(raw string) (sourceSpec, error) {
	rest := raw[len("official"):]
	rest = strings.TrimLeft(rest, ":")
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return sourceSpec{}, &Error{Code: CodeInvalidInput, Message: "official source needs a skill name or path"}
	}
	parts := strings.Split(rest, "/")
	if err := validatePathParts(parts); err != nil {
		return sourceSpec{}, err
	}
	name := parts[len(parts)-1]
	return sourceSpec{
		Kind:         sourceOfficial,
		Raw:          "official:" + strings.Join(parts, "/"),
		OfficialPath: "official/" + strings.Join(parts, "/"),
		OfficialName: name,
	}, nil
}

func validateRef(ref string) error {
	if !refPattern.MatchString(ref) || strings.Contains(ref, "..") ||
		strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") || strings.Contains(ref, "//") {
		return &Error{Code: CodeInvalidInput, Message: "git ref is invalid"}
	}
	return nil
}

func validatePathParts(parts []string) error {
	total := 0
	for _, part := range parts {
		if !pathSegmentPattern.MatchString(part) {
			return &Error{Code: skill.CodeInvalidPath, Message: "source path contains an invalid segment"}
		}
		total += len(part) + 1
	}
	if total > 512 {
		return &Error{Code: skill.CodeInvalidPath, Message: "source path is too long"}
	}
	return nil
}

func joinPath(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	return "/" + strings.Join(parts, "/")
}
