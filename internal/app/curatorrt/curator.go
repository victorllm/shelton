package curatorrt

import (
	"shelton/internal/model"

	"shelton/internal/config"
	"shelton/internal/curator"
	memorystore "shelton/internal/memory"
	"shelton/internal/provider"
	"shelton/internal/provider/factory"
	skillstore "shelton/internal/skill"
)

// CuratorCLIOptions configures offline curator commands.
type CuratorCLIOptions struct {
	Home       string
	Profile    string
	ConfigFile string
}

// CuratorCLIService exposes curator state without taking the profile lock. It
// opens the state database read-only and only when a model review requests a
// transcript, so status and apply work while serve is running.
type CuratorCLIService struct {
	Paths   config.Paths
	Service *curator.Service

	modelWarning string
}

// OpenCuratorCLI loads profile configuration and constructs the offline
// curator service.
func OpenCuratorCLI(options CuratorCLIOptions, transcript curator.TranscriptSource) (*CuratorCLIService, error) {
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return nil, err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.curator.cli", err)
	}
	memories, err := memorystore.New(memorystore.Options{
		Dir:         res.Paths.MemoriesDir(),
		MemoryLimit: res.Config.Memory.MemoryLimitChars,
		UserLimit:   res.Config.Memory.UserLimitChars,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.curator.cli", err)
	}
	skills, err := skillstore.New(skillstore.Options{
		Dir:              res.Paths.SkillsDir(),
		ExternalDirs:     res.Config.Skills.ExternalDirs,
		BundleDir:        res.Paths.SkillBundlesDir(),
		IndexTokenBudget: res.Config.Skills.IndexTokenBudget,
		AllowAgentCreate: res.Config.Skills.AllowAgentCreate,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.curator.cli", err)
	}
	var target *provider.Target
	var warning string
	if _, ok := res.Config.Auxiliary["curator"]; ok {
		router, routerErr := factory.NewRouter(res.Config, func(key string) string {
			return res.Env[key]
		})
		if routerErr != nil {
			warning = "auxiliary.curator is configured but the provider router could not be built: " + routerErr.Error()
		} else {
			target, routerErr = factory.AuxiliaryTarget(router, res.Config.Auxiliary["curator"])
			if routerErr != nil {
				warning = "auxiliary.curator could not be resolved: " + routerErr.Error()
			}
		}
	}
	service, err := curator.New(curator.Options{
		Dir:        res.Paths.CuratorDir(),
		Memories:   memories,
		Transcript: transcript,
		Target:     target,
		AutoCurate: res.Config.Memory.AutoCurate,
		Skills: func() ([]curator.SkillInfo, error) {
			entries, err := skills.ListAll()
			if err != nil {
				return nil, err
			}
			infos := make([]curator.SkillInfo, 0, len(entries))
			for _, entry := range entries {
				infos = append(infos, curator.SkillInfo{
					Name:     entry.Name,
					Source:   string(entry.Source),
					ReadOnly: entry.ReadOnly,
				})
			}
			return infos, nil
		},
	})
	if err != nil {
		return nil, err
	}
	return &CuratorCLIService{Paths: res.Paths, Service: service, modelWarning: warning}, nil
}

// ModelWarning reports a non-fatal auxiliary model configuration problem.
func (s *CuratorCLIService) ModelWarning() string {
	if s == nil {
		return ""
	}
	return s.modelWarning
}
