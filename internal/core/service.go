package core

import "context"

// ServiceInstance is one server: what it is, and where it lives.
type ServiceInstance struct {
	Service Service
	// Dir holds the server's data and configuration, and nothing else.
	Dir       string
	Toolchain Environment
}

// ServiceDriver runs one kind of service. Its server listens on the loopback
// port the instance has for that kind.
type ServiceDriver interface {
	Kind() ServiceKind
	// CheckSettings rejects the settings that belong to rig.
	CheckSettings(settings map[string]any) error
	// Prepare makes the data directory and the configuration as they should be,
	// and returns how to run the server. The caller sets the process's key.
	Prepare(ctx context.Context, server ServiceInstance, instance Instance) (ProcessSpec, error)
	// Provision waits until the running server answers, and creates what the
	// instance needs in it. Repeating it changes nothing.
	Provision(ctx context.Context, server ServiceInstance, instance Instance) error
}

// DataKeeper is a driver of a service that keeps data of an instance beyond
// what lies in the instance's own directory.
type DataKeeper interface {
	// Backup writes the instance's development data into a new file.
	Backup(ctx context.Context, server ServiceInstance, instance Instance, file string) error
	// Drop deletes all of the instance's data, test data included.
	Drop(ctx context.Context, server ServiceInstance, instance Instance) error
}

// checkServices lets each driver look at the settings of its service.
func (a *App) checkServices(cfg Config) error {
	for _, driver := range a.deps.Services {
		service, ok := cfg.Services[driver.Kind()]
		if !ok {
			continue
		}
		if err := driver.CheckSettings(service.Settings); err != nil {
			return err
		}
	}
	return nil
}
