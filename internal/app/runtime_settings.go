package app

func (r *Runtime) settings() *RuntimeSettings {
	if r == nil {
		return nil
	}
	return r.settingsPtr.Load()
}

func (r *Runtime) publishSettings(settings *RuntimeSettings) {
	if r == nil || settings == nil {
		return
	}
	r.settingsPtr.Store(settings)
}
