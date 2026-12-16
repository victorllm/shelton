package agentops

import (
	"context"

	"shelton/internal/config"
	"shelton/internal/model"
	skillstore "shelton/internal/skill"
	"shelton/internal/skill/hub"
)

// SkillsCLIOptions configures offline skill and bundle management.
type SkillsCLIOptions struct {
	Home       string
	Profile    string
	ConfigFile string
}

// SkillsCLIService exposes hub imports, lock verification, the skill index and
// bundle files without starting a runtime or opening the database.
type SkillsCLIService struct {
	Paths        config.Paths
	ExternalDirs []string
	Hub          *hub.Installer
	Manager      *skillstore.Manager

	bundleDir string
	bundles   []skillstore.Bundle
	issues    []skillstore.BundleIssue
}

// OpenSkillsCLI loads profile configuration and constructs the offline skill
// service. Callers that mutate profile files hold the exclusive profile lock;
// the service itself does not acquire it.
func OpenSkillsCLI(options SkillsCLIOptions) (*SkillsCLIService, error) {
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return nil, err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.skills.cli", err)
	}
	installer, err := hub.New(hub.Options{
		SkillsDir:    res.Paths.SkillsDir(),
		ExternalDirs: res.Config.Skills.ExternalDirs,
	})
	if err != nil {
		return nil, err
	}
	manager, err := skillstore.New(skillstore.Options{
		Dir:              res.Paths.SkillsDir(),
		ExternalDirs:     res.Config.Skills.ExternalDirs,
		BundleDir:        res.Paths.SkillBundlesDir(),
		IndexTokenBudget: res.Config.Skills.IndexTokenBudget,
		AllowAgentCreate: res.Config.Skills.AllowAgentCreate,
	})
	if err != nil {
		return nil, err
	}
	service := &SkillsCLIService{
		Paths:        res.Paths,
		ExternalDirs: append([]string(nil), res.Config.Skills.ExternalDirs...),
		Hub:          installer,
		Manager:      manager,
		bundleDir:    res.Paths.SkillBundlesDir(),
	}
	if err := service.ReloadBundles(); err != nil {
		return nil, err
	}
	return service, nil
}

// ReloadBundles refreshes the in-memory bundle list from disk.
func (s *SkillsCLIService) ReloadBundles() error {
	bundles, issues, err := skillstore.LoadBundles(s.bundleDir)
	if err != nil {
		return err
	}
	s.bundles = bundles
	s.issues = issues
	return nil
}

// Bundles returns the loaded bundles.
func (s *SkillsCLIService) Bundles() []skillstore.Bundle {
	return append([]skillstore.Bundle(nil), s.bundles...)
}

// BundleIssues returns bundle files that were skipped.
func (s *SkillsCLIService) BundleIssues() []skillstore.BundleIssue {
	return append([]skillstore.BundleIssue(nil), s.issues...)
}

// List returns every discovered skill without availability filtering.
func (s *SkillsCLIService) List() ([]skillstore.Entry, error) {
	return s.Manager.ListAll()
}

// Install imports one skill through the hub.
func (s *SkillsCLIService) Install(ctx context.Context, request hub.InstallRequest) (hub.InstallResult, error) {
	return s.Hub.Install(ctx, request)
}

// Lock returns the parsed skills/.hub/lock.json.
func (s *SkillsCLIService) Lock(ctx context.Context) (hub.LockFile, error) {
	return s.Hub.Lock(ctx)
}

// Verify recomputes installed tree hashes.
func (s *SkillsCLIService) Verify(ctx context.Context) ([]hub.VerifyResult, error) {
	return s.Hub.Verify(ctx)
}

// CreateBundle writes one bundle YAML file.
func (s *SkillsCLIService) CreateBundle(name, description, instruction string, skills []string, force bool) (skillstore.Bundle, error) {
	bundle, err := skillstore.CreateBundle(s.bundleDir, name, description, instruction, skills, force)
	if err != nil {
		return skillstore.Bundle{}, err
	}
	if err := s.ReloadBundles(); err != nil {
		return skillstore.Bundle{}, err
	}
	return bundle, nil
}

// DeleteBundle removes one bundle YAML file.
func (s *SkillsCLIService) DeleteBundle(name string) error {
	if err := skillstore.DeleteBundle(s.bundleDir, name); err != nil {
		return err
	}
	return s.ReloadBundles()
}
