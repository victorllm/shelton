package cron

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"shelton/internal/model"
)

const (
	maxJobNameRunes = 128
	maxJobSkills    = 32
	maxJobWorkdir   = 4096
	maxJobPrompt    = 256 * 1024
	maxJobScript    = 64 * 1024
)

// CreateRequest describes a new cron job. Script mode bypasses the model.
type CreateRequest struct {
	Name         string
	ScheduleKind model.CronScheduleKind
	ScheduleExpr string
	Timezone     string
	Prompt       string
	Skills       []string
	Workdir      string
	Script       string
	Delivery     *model.CronDelivery
	Paused       bool
}

// ServiceOptions configures job management. Zero values use the wall clock and
// crypto/rand ids.
type ServiceOptions struct {
	Store Store
	Now   func() time.Time
	NewID func() (string, error)
}

// Service validates and persists cron jobs. It never executes them; the
// scheduler owns due jobs so management stays usable from CLI and tools.
type Service struct {
	store Store
	now   func() time.Time
	newID func() (string, error)
}

// NewService validates options and returns a job service.
func NewService(options ServiceOptions) (*Service, error) {
	if options.Store == nil {
		return nil, model.NewError(model.CodeInvalidInput, "cron.service", "store is nil")
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	newID := options.NewID
	if newID == nil {
		newID = func() (string, error) { return randomID("job") }
	}
	return &Service{store: options.Store, now: now, newID: newID}, nil
}

// Create validates and inserts a job with its first next_run_at.
func (s *Service) Create(ctx context.Context, request CreateRequest) (model.CronJob, error) {
	if s == nil {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service", "service is nil")
	}
	if ctx == nil {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return model.CronJob{}, model.WrapError(model.CodeCanceled, "cron.service", err)
	}
	now := s.now().UTC()
	job, err := s.buildJob(request, now)
	if err != nil {
		return model.CronJob{}, err
	}
	if _, err := s.store.GetCronJobByName(ctx, job.Name); err == nil {
		return model.CronJob{}, model.NewError(model.CodeConflict, "cron.service",
			fmt.Sprintf("cron job %q already exists", job.Name))
	} else if !model.IsCode(err, model.CodeNotFound) {
		return model.CronJob{}, err
	}
	if err := s.store.CreateCronJob(ctx, job); err != nil {
		return model.CronJob{}, err
	}
	return s.store.GetCronJob(ctx, job.ID)
}

func (s *Service) buildJob(request CreateRequest, now time.Time) (model.CronJob, error) {
	name := strings.TrimSpace(request.Name)
	if err := validateJobName(name); err != nil {
		return model.CronJob{}, err
	}
	prompt := strings.TrimSpace(request.Prompt)
	script := strings.TrimSpace(request.Script)
	if prompt == "" && script == "" {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service",
			"cron job needs a prompt or a script")
	}
	if prompt != "" && script != "" {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service",
			"cron job cannot have both a prompt and a script; script mode skips the model")
	}
	if utf8.RuneCountInString(prompt) > maxJobPrompt {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service",
			fmt.Sprintf("prompt exceeds %d runes", maxJobPrompt))
	}
	if len(script) > maxJobScript {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service",
			fmt.Sprintf("script exceeds %d bytes", maxJobScript))
	}

	schedule, err := ParseSchedule(request.ScheduleKind, request.ScheduleExpr, request.Timezone)
	if err != nil {
		return model.CronJob{}, err
	}
	next := schedule.Next(now)
	if !request.Paused && next.IsZero() {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service",
			"schedule has no future run; at timestamps must be in the future")
	}
	if request.Paused {
		next = time.Time{}
	}

	skills, err := normalizeSkills(request.Skills)
	if err != nil {
		return model.CronJob{}, err
	}
	workdir, err := normalizeWorkdir(request.Workdir)
	if err != nil {
		return model.CronJob{}, err
	}
	if request.Delivery != nil {
		delivery := *request.Delivery
		delivery.Platform = strings.TrimSpace(delivery.Platform)
		delivery.ChatID = strings.TrimSpace(delivery.ChatID)
		delivery.ThreadID = strings.TrimSpace(delivery.ThreadID)
		if err := delivery.Validate(); err != nil {
			return model.CronJob{}, err
		}
		request.Delivery = &delivery
	}

	id, err := s.newID()
	if err != nil {
		return model.CronJob{}, model.WrapError(model.CodeInternal, "cron.service", err)
	}
	job := model.CronJob{
		ID:           id,
		Name:         name,
		ScheduleKind: schedule.Kind(),
		ScheduleExpr: schedule.Expr(),
		Timezone:     strings.TrimSpace(request.Timezone),
		Prompt:       prompt,
		Skills:       skills,
		Workdir:      workdir,
		Script:       script,
		Delivery:     request.Delivery,
		Paused:       request.Paused,
		NextRunAt:    next,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := job.Validate(); err != nil {
		return model.CronJob{}, err
	}
	return job, nil
}

// Get resolves a job by exact id, then by name.
func (s *Service) Get(ctx context.Context, ref string) (model.CronJob, error) {
	if s == nil {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service", "service is nil")
	}
	if ctx == nil {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service", "context is nil")
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return model.CronJob{}, model.NewError(model.CodeInvalidInput, "cron.service", "job reference is empty")
	}
	job, err := s.store.GetCronJob(ctx, ref)
	if err == nil {
		return job, nil
	}
	if !model.IsCode(err, model.CodeNotFound) {
		return model.CronJob{}, err
	}
	job, err = s.store.GetCronJobByName(ctx, ref)
	if err != nil {
		if model.IsCode(err, model.CodeNotFound) {
			return model.CronJob{}, model.NewError(model.CodeNotFound, "cron.service",
				fmt.Sprintf("cron job %q not found", ref))
		}
		return model.CronJob{}, err
	}
	return job, nil
}

// List returns every job ordered by creation time.
func (s *Service) List(ctx context.Context) ([]model.CronJob, error) {
	if s == nil {
		return nil, model.NewError(model.CodeInvalidInput, "cron.service", "service is nil")
	}
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "cron.service", "context is nil")
	}
	return s.store.ListCronJobs(ctx)
}

// Pause stops scheduling a job. It is idempotent.
func (s *Service) Pause(ctx context.Context, ref string) (model.CronJob, error) {
	job, err := s.Get(ctx, ref)
	if err != nil {
		return model.CronJob{}, err
	}
	if job.Paused {
		return job, nil
	}
	if _, err := s.store.SetCronJobPaused(ctx, job.ID, true, time.Time{}, s.now().UTC()); err != nil {
		return model.CronJob{}, err
	}
	return s.Get(ctx, job.ID)
}

// Resume schedules a paused job from the next occurrence after now.
func (s *Service) Resume(ctx context.Context, ref string) (model.CronJob, error) {
	job, err := s.Get(ctx, ref)
	if err != nil {
		return model.CronJob{}, err
	}
	if !job.Paused {
		return job, nil
	}
	schedule, err := ParseSchedule(job.ScheduleKind, job.ScheduleExpr, job.Timezone)
	if err != nil {
		return model.CronJob{}, model.WrapError(model.CodeInvalidInput, "cron.service", err)
	}
	next := schedule.Next(s.now().UTC())
	if next.IsZero() {
		return model.CronJob{}, model.NewError(model.CodeConflict, "cron.service",
			"one-shot schedule has no future run; create a new job instead")
	}
	if _, err := s.store.SetCronJobPaused(ctx, job.ID, false, next, s.now().UTC()); err != nil {
		return model.CronJob{}, err
	}
	return s.Get(ctx, job.ID)
}

// RunNow makes an existing job due on the next scheduler tick without waiting
// for its regular schedule.
func (s *Service) RunNow(ctx context.Context, ref string) (model.CronJob, error) {
	job, err := s.Get(ctx, ref)
	if err != nil {
		return model.CronJob{}, err
	}
	if _, err := s.store.ScheduleCronJobNow(ctx, job.ID, s.now().UTC()); err != nil {
		return model.CronJob{}, err
	}
	return s.Get(ctx, job.ID)
}

// Delete removes a job while retaining its run history for audit.
func (s *Service) Delete(ctx context.Context, ref string) (model.CronJob, error) {
	job, err := s.Get(ctx, ref)
	if err != nil {
		return model.CronJob{}, err
	}
	deleted, err := s.store.DeleteCronJob(ctx, job.ID)
	if err != nil {
		return model.CronJob{}, err
	}
	if !deleted {
		return model.CronJob{}, model.NewError(model.CodeNotFound, "cron.service",
			fmt.Sprintf("cron job %q not found", ref))
	}
	return job, nil
}

// Runs returns a job's newest runs.
func (s *Service) Runs(ctx context.Context, ref string, limit int) ([]model.CronRun, error) {
	job, err := s.Get(ctx, ref)
	if err != nil {
		return nil, err
	}
	return s.store.CronRuns(ctx, job.ID, limit)
}

func validateJobName(name string) error {
	if name == "" {
		return model.NewError(model.CodeInvalidInput, "cron.service", "job name is empty")
	}
	if utf8.RuneCountInString(name) > maxJobNameRunes {
		return model.NewError(model.CodeInvalidInput, "cron.service",
			fmt.Sprintf("job name exceeds %d runes", maxJobNameRunes))
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return model.NewError(model.CodeInvalidInput, "cron.service",
				"job name contains a control character")
		}
	}
	return nil
}

func normalizeSkills(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) > maxJobSkills {
		return nil, model.NewError(model.CodeInvalidInput, "cron.service",
			fmt.Sprintf("a job may reference at most %d skills", maxJobSkills))
	}
	seen := make(map[string]struct{}, len(values))
	skills := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if !validSkillName(value) {
			return nil, model.NewError(model.CodeInvalidInput, "cron.service",
				fmt.Sprintf("invalid skill name %q", value))
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		skills = append(skills, value)
	}
	return skills, nil
}

func validSkillName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for index := 0; index < len(name); index++ {
		c := name[index]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case index > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

func normalizeWorkdir(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if len(value) > maxJobWorkdir {
		return "", model.NewError(model.CodeInvalidInput, "cron.service", "workdir path is too long")
	}
	if !filepath.IsAbs(value) {
		return "", model.NewError(model.CodeInvalidInput, "cron.service",
			"workdir must be an absolute path")
	}
	cleaned := filepath.Clean(value)
	info, err := os.Stat(cleaned)
	if err != nil {
		return "", model.NewError(model.CodeInvalidInput, "cron.service",
			fmt.Sprintf("workdir %q is not accessible", cleaned))
	}
	if !info.IsDir() {
		return "", model.NewError(model.CodeInvalidInput, "cron.service",
			fmt.Sprintf("workdir %q is not a directory", cleaned))
	}
	return cleaned, nil
}

func randomID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate %s id: %w", prefix, err)
	}
	return prefix + "_" + hex.EncodeToString(raw[:]), nil
}
