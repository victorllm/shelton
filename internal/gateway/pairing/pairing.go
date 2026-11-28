// Package pairing implements DM pairing grants for gateway platforms
// (design.md §13.4).
//
// State lives in a 0600 JSON file so `shelton pairing approve` can grant access
// while `shelton serve` is running. Every mutation takes a cross-process lock
// and replaces the file atomically; reads observe a consistent snapshot.
// Pairing codes are never written to logs or included in errors.
package pairing

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"shelton/internal/model"
)

const (
	// Version is the current pairing file schema version.
	Version = 1
	// CodeLength is the number of characters in a pairing code.
	CodeLength = 8
	// codeAlphabet has 32 unambiguous characters: digits 2-9 and letters
	// without I and O.
	codeAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"

	defaultMaxPending                  = 3
	defaultCodeTTL                     = time.Hour
	defaultRequestInterval             = 10 * time.Minute
	defaultMaxFailures                 = 5
	defaultLockout                     = time.Hour
	lockRetryInterval                  = 10 * time.Millisecond
	stateFileMode          os.FileMode = 0o600
	stateDirMode           os.FileMode = 0o700
)

var (
	// ErrAlreadyApproved reports that the user already has a pairing grant.
	ErrAlreadyApproved = errors.New("pairing: user is already approved")
	// ErrRateLimited reports that the user requested a code too recently.
	ErrRateLimited = errors.New("pairing: pairing request is rate limited")
	// ErrPendingLimit reports that the platform has too many pending codes.
	ErrPendingLimit = errors.New("pairing: too many pending pairing requests")
	// ErrInvalidCode reports an unknown or expired pairing code.
	ErrInvalidCode = errors.New("pairing: invalid pairing code")
	// ErrLocked reports that approval attempts are temporarily locked.
	ErrLocked = errors.New("pairing: pairing approvals are locked")
	// ErrNotFound reports that no matching grant or request exists.
	ErrNotFound = errors.New("pairing: pairing entry not found")
)

// RetryError adds a retry hint to a sentinel error.
type RetryError struct {
	Kind       error
	RetryAfter time.Duration
}

// Error implements error without exposing any pairing code.
func (e *RetryError) Error() string {
	if e.RetryAfter <= 0 {
		return e.Kind.Error()
	}
	return fmt.Sprintf("%s (retry after %s)", e.Kind, e.RetryAfter.Round(time.Second))
}

// Unwrap exposes the sentinel for errors.Is.
func (e *RetryError) Unwrap() error { return e.Kind }

// Is supports errors.Is(err, ErrRateLimited) through the wrapped sentinel.
func (e *RetryError) Is(target error) bool { return errors.Is(e.Kind, target) }

// Request is one pending pairing request. Code is returned only to the
// requesting adapter, which sends it to that user.
type Request struct {
	Platform  string
	UserID    string
	UserName  string
	Code      string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Pending is a listing view without the code.
type Pending struct {
	Platform  string
	UserID    string
	UserName  string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Approval is one persisted pairing grant.
type Approval struct {
	Platform   string
	UserID     string
	UserName   string
	ApprovedAt time.Time
}

// Options configures a Store. Zero values select the documented defaults.
type Options struct {
	Path string
	// Now defaults to time.Now.
	Now func() time.Time
	// Rand defaults to crypto/rand.Reader.
	Rand            io.Reader
	MaxPending      int
	CodeTTL         time.Duration
	RequestInterval time.Duration
	MaxFailures     int
	Lockout         time.Duration
}

// Store is a file-backed pairing store safe for concurrent and cross-process
// use.
type Store struct {
	path            string
	now             func() time.Time
	random          io.Reader
	maxPending      int
	codeTTL         time.Duration
	requestInterval time.Duration
	maxFailures     int
	lockout         time.Duration
}

// Open opens the pairing store at path, creating a missing file lazily.
func Open(path string) (*Store, error) {
	return New(Options{Path: path})
}

// New opens a pairing store with explicit options.
func New(options Options) (*Store, error) {
	path := strings.TrimSpace(options.Path)
	if path == "" {
		return nil, model.NewError(model.CodeInvalidInput, "pairing.open", "pairing file path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), stateDirMode); err != nil {
		return nil, model.WrapError(model.CodeInternal, "pairing.open", err)
	}
	store := &Store{
		path:            path,
		now:             options.Now,
		random:          options.Rand,
		maxPending:      options.MaxPending,
		codeTTL:         options.CodeTTL,
		requestInterval: options.RequestInterval,
		maxFailures:     options.MaxFailures,
		lockout:         options.Lockout,
	}
	if store.now == nil {
		store.now = time.Now
	}
	if store.random == nil {
		store.random = rand.Reader
	}
	if store.maxPending <= 0 {
		store.maxPending = defaultMaxPending
	}
	if store.codeTTL <= 0 {
		store.codeTTL = defaultCodeTTL
	}
	if store.requestInterval <= 0 {
		store.requestInterval = defaultRequestInterval
	}
	if store.maxFailures <= 0 {
		store.maxFailures = defaultMaxFailures
	}
	if store.lockout <= 0 {
		store.lockout = defaultLockout
	}
	return store, nil
}

// Path returns the pairing state file path.
func (s *Store) Path() string { return s.path }

// Request returns a pairing code for an unknown DM user. Re-requesting within
// RequestInterval returns the existing unexpired code instead of creating a
// new one, so a user who lost the message is not rate limited for no reason.
func (s *Store) Request(ctx context.Context, platform, userID, userName string) (Request, error) {
	platform, userID, userName, err := normalizeIdentity(platform, userID, userName)
	if err != nil {
		return Request{}, err
	}
	now := s.now().UTC()
	var result Request
	err = s.withLock(ctx, func() error {
		state, err := s.load()
		if err != nil {
			return err
		}
		ps := state.platformLocked(platform)
		s.purgeLocked(ps, now)

		if remaining := ps.remainingLock(now); remaining > 0 {
			return &RetryError{Kind: ErrLocked, RetryAfter: remaining}
		}
		if approvedIndex(ps, userID) >= 0 {
			return ErrAlreadyApproved
		}
		if index := pendingIndex(ps, userID); index >= 0 {
			pending := ps.Pending[index]
			if now.Sub(pending.CreatedAt) < s.requestInterval {
				result = pending.request()
				result.Platform = platform
				return nil
			}
			// The code is older than the request interval; replace it.
			ps.Pending = append(ps.Pending[:index], ps.Pending[index+1:]...)
		}
		if last, ok := ps.LastRequested[userID]; ok && !last.IsZero() {
			if elapsed := now.Sub(last); elapsed < s.requestInterval {
				return &RetryError{Kind: ErrRateLimited, RetryAfter: s.requestInterval - elapsed}
			}
		}
		if len(ps.Pending) >= s.maxPending {
			return ErrPendingLimit
		}

		code, err := s.newCode(ps)
		if err != nil {
			return err
		}
		record := pendingRecord{
			UserID:    userID,
			UserName:  userName,
			Code:      code,
			CreatedAt: now,
			ExpiresAt: now.Add(s.codeTTL),
		}
		ps.Pending = append(ps.Pending, record)
		ps.LastRequested[userID] = now
		if err := s.save(state); err != nil {
			return err
		}
		result = record.request()
		result.Platform = platform
		return nil
	})
	return result, err
}

// Approve consumes a pending code and persists the grant. A wrong code counts
// as a failed attempt; MaxFailures failures lock approvals for Lockout.
func (s *Store) Approve(ctx context.Context, platform, code string) (Approval, error) {
	platform = normalizePlatform(platform)
	code = strings.ToUpper(strings.TrimSpace(code))
	if platform == "" {
		return Approval{}, model.NewError(model.CodeInvalidInput, "pairing.approve", "platform is empty")
	}
	if code == "" {
		return Approval{}, model.NewError(model.CodeInvalidInput, "pairing.approve", "pairing code is empty")
	}
	now := s.now().UTC()
	var approval Approval
	err := s.withLock(ctx, func() error {
		state, err := s.load()
		if err != nil {
			return err
		}
		ps := state.platformLocked(platform)
		s.purgeLocked(ps, now)

		if remaining := ps.remainingLock(now); remaining > 0 {
			return &RetryError{Kind: ErrLocked, RetryAfter: remaining}
		}
		index := matchingCode(ps, code)
		if index < 0 {
			ps.FailedAttempts++
			if ps.FailedAttempts >= s.maxFailures {
				ps.FailedAttempts = 0
				ps.LockedUntil = now.Add(s.lockout)
				if err := s.save(state); err != nil {
					return err
				}
				return &RetryError{Kind: ErrLocked, RetryAfter: s.lockout}
			}
			if err := s.save(state); err != nil {
				return err
			}
			return ErrInvalidCode
		}

		pending := ps.Pending[index]
		ps.Pending = append(ps.Pending[:index], ps.Pending[index+1:]...)
		ps.FailedAttempts = 0
		approval = Approval{
			Platform:   platform,
			UserID:     pending.UserID,
			UserName:   pending.UserName,
			ApprovedAt: now,
		}
		if existing := approvedIndex(ps, pending.UserID); existing >= 0 {
			ps.Approved[existing] = toApprovalRecord(approval)
		} else {
			ps.Approved = append(ps.Approved, toApprovalRecord(approval))
		}
		return s.save(state)
	})
	return approval, err
}

// IsApproved reports whether the user has a persisted grant.
func (s *Store) IsApproved(ctx context.Context, platform, userID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, model.WrapError(model.CodeCanceled, "pairing.approved", err)
	}
	platform = normalizePlatform(platform)
	userID = strings.TrimSpace(userID)
	if platform == "" || userID == "" {
		return false, nil
	}
	state, err := s.load()
	if err != nil {
		return false, err
	}
	ps := state.Platforms[platform]
	if ps == nil {
		return false, nil
	}
	return approvedIndex(ps, userID) >= 0, nil
}

// List returns pending requests (without codes) and approvals for every
// platform, sorted for stable CLI output.
func (s *Store) List(ctx context.Context) ([]Pending, []Approval, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, model.WrapError(model.CodeCanceled, "pairing.list", err)
	}
	state, err := s.load()
	if err != nil {
		return nil, nil, err
	}
	now := s.now().UTC()
	var pending []Pending
	var approved []Approval
	for platform, ps := range state.Platforms {
		if ps == nil {
			continue
		}
		s.purgeLocked(ps, now)
		for _, entry := range ps.Pending {
			pending = append(pending, Pending{
				Platform:  platform,
				UserID:    entry.UserID,
				UserName:  entry.UserName,
				CreatedAt: entry.CreatedAt,
				ExpiresAt: entry.ExpiresAt,
			})
		}
		for _, entry := range ps.Approved {
			approved = append(approved, Approval{
				Platform:   platform,
				UserID:     entry.UserID,
				UserName:   entry.UserName,
				ApprovedAt: entry.ApprovedAt,
			})
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].Platform != pending[j].Platform {
			return pending[i].Platform < pending[j].Platform
		}
		return pending[i].UserID < pending[j].UserID
	})
	sort.Slice(approved, func(i, j int) bool {
		if approved[i].Platform != approved[j].Platform {
			return approved[i].Platform < approved[j].Platform
		}
		return approved[i].UserID < approved[j].UserID
	})
	return pending, approved, nil
}

// Revoke removes a user's grant and any pending request. It reports whether a
// grant existed.
func (s *Store) Revoke(ctx context.Context, platform, userID string) (bool, error) {
	platform, userID, _, err := normalizeIdentity(platform, userID, "")
	if err != nil {
		return false, err
	}
	var removed bool
	err = s.withLock(ctx, func() error {
		state, err := s.load()
		if err != nil {
			return err
		}
		ps := state.platformLocked(platform)
		s.purgeLocked(ps, s.now().UTC())
		if index := approvedIndex(ps, userID); index >= 0 {
			ps.Approved = append(ps.Approved[:index], ps.Approved[index+1:]...)
			removed = true
		}
		if index := pendingIndex(ps, userID); index >= 0 {
			ps.Pending = append(ps.Pending[:index], ps.Pending[index+1:]...)
			removed = true
		}
		delete(ps.LastRequested, userID)
		return s.save(state)
	})
	return removed, err
}

func (s *Store) newCode(ps *platformState) (string, error) {
	for attempt := 0; attempt < 8; attempt++ {
		code, err := randomCode(s.random)
		if err != nil {
			return "", err
		}
		if matchingCode(ps, code) < 0 {
			return code, nil
		}
	}
	return "", model.NewError(model.CodeInternal, "pairing.code", "could not generate a unique pairing code")
}

func randomCode(reader io.Reader) (string, error) {
	var raw [CodeLength]byte
	if _, err := io.ReadFull(reader, raw[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "pairing.code", err)
	}
	out := make([]byte, CodeLength)
	for i, b := range raw {
		// len(codeAlphabet) is 32, which divides 256, so the modulo is uniform.
		out[i] = codeAlphabet[int(b)%len(codeAlphabet)]
	}
	return string(out), nil
}

// purgeLocked drops expired pending requests and finished lockouts.
func (s *Store) purgeLocked(ps *platformState, now time.Time) {
	kept := ps.Pending[:0]
	for _, entry := range ps.Pending {
		if entry.ExpiresAt.After(now) {
			kept = append(kept, entry)
		}
	}
	ps.Pending = kept
	if !ps.LockedUntil.IsZero() && !ps.LockedUntil.After(now) {
		ps.LockedUntil = time.Time{}
		ps.FailedAttempts = 0
	}
}

func (s *Store) load() (*state, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return newState(), nil
		}
		return nil, model.WrapErrorf(model.CodeInternal, "pairing.load", err, "%s", s.path)
	}
	if len(data) == 0 {
		return newState(), nil
	}
	var stored state
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, model.WrapErrorf(model.CodeInternal, "pairing.load", err,
			"%s is not valid pairing state; refusing to reset authorizations", s.path)
	}
	if stored.Version > Version {
		return nil, model.NewError(model.CodeInternal, "pairing.load",
			fmt.Sprintf("pairing file %s uses unsupported version %d", s.path, stored.Version))
	}
	if stored.Platforms == nil {
		stored.Platforms = make(map[string]*platformState)
	}
	for platform, ps := range stored.Platforms {
		if ps == nil {
			delete(stored.Platforms, platform)
			continue
		}
		if ps.LastRequested == nil {
			ps.LastRequested = make(map[string]time.Time)
		}
	}
	return &stored, nil
}

func (s *Store) save(stored *state) error {
	stored.Version = Version
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return model.WrapError(model.CodeInternal, "pairing.save", err)
	}
	data = append(data, '\n')
	if err := writeAtomic(s.path, data); err != nil {
		return model.WrapErrorf(model.CodeInternal, "pairing.save", err, "%s", s.path)
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".pairings-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(stateFileMode); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	if dirFile, err := os.Open(dir); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}

type state struct {
	Version   int                       `json:"version"`
	Platforms map[string]*platformState `json:"platforms"`
}

type platformState struct {
	Pending        []pendingRecord      `json:"pending,omitempty"`
	Approved       []approvalRecord     `json:"approved,omitempty"`
	LastRequested  map[string]time.Time `json:"last_requested,omitempty"`
	FailedAttempts int                  `json:"failed_attempts,omitempty"`
	LockedUntil    time.Time            `json:"locked_until,omitempty"`
}

type pendingRecord struct {
	UserID    string    `json:"user_id"`
	UserName  string    `json:"user_name,omitempty"`
	Code      string    `json:"code"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type approvalRecord struct {
	UserID     string    `json:"user_id"`
	UserName   string    `json:"user_name,omitempty"`
	ApprovedAt time.Time `json:"approved_at"`
}

func (r pendingRecord) request() Request {
	return Request{
		UserID:    r.UserID,
		UserName:  r.UserName,
		Code:      r.Code,
		CreatedAt: r.CreatedAt,
		ExpiresAt: r.ExpiresAt,
	}
}

func toApprovalRecord(a Approval) approvalRecord {
	return approvalRecord{
		UserID:     a.UserID,
		UserName:   a.UserName,
		ApprovedAt: a.ApprovedAt,
	}
}

func newState() *state {
	return &state{Version: Version, Platforms: make(map[string]*platformState)}
}

func (s *state) platformLocked(platform string) *platformState {
	ps := s.Platforms[platform]
	if ps == nil {
		ps = &platformState{LastRequested: make(map[string]time.Time)}
		s.Platforms[platform] = ps
	}
	if ps.LastRequested == nil {
		ps.LastRequested = make(map[string]time.Time)
	}
	return ps
}

func (ps *platformState) remainingLock(now time.Time) time.Duration {
	if ps.LockedUntil.IsZero() || !ps.LockedUntil.After(now) {
		return 0
	}
	return ps.LockedUntil.Sub(now)
}

func approvedIndex(ps *platformState, userID string) int {
	for i, entry := range ps.Approved {
		if entry.UserID == userID {
			return i
		}
	}
	return -1
}

func pendingIndex(ps *platformState, userID string) int {
	for i, entry := range ps.Pending {
		if entry.UserID == userID {
			return i
		}
	}
	return -1
}

func matchingCode(ps *platformState, code string) int {
	for i, entry := range ps.Pending {
		if subtle.ConstantTimeCompare([]byte(entry.Code), []byte(code)) == 1 {
			return i
		}
	}
	return -1
}

func normalizePlatform(platform string) string {
	return strings.ToLower(strings.TrimSpace(platform))
}

func normalizeIdentity(platform, userID, userName string) (string, string, string, error) {
	platform = normalizePlatform(platform)
	userID = strings.TrimSpace(userID)
	userName = strings.TrimSpace(userName)
	if platform == "" {
		return "", "", "", model.NewError(model.CodeInvalidInput, "pairing.identity", "platform is empty")
	}
	if userID == "" {
		return "", "", "", model.NewError(model.CodeInvalidInput, "pairing.identity", "user id is empty")
	}
	return platform, userID, userName, nil
}
