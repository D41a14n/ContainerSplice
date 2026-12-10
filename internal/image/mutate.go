package image

import (
	"fmt"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
)

// ConfigChange lists config edits. A nil / empty field leaves the base value
// untouched, except where noted.
type ConfigChange struct {
	Env          []string          // "K=V"; replaces an existing K, else appended
	Labels       map[string]string // merged over existing labels
	User         string
	Workdir      string
	Entrypoint   []string // exec form; replaces
	Cmd          []string // exec form; replaces
	ExposedPorts []string // "80", "80/tcp", "53/udp"; added
	Volumes      []string // added
	StopSignal   string
	Shell        []string
	Healthcheck  *v1.HealthConfig // replaces; Test []string{"NONE"} disables

	ClearEntrypoint bool     // unset the base entrypoint (when Entrypoint is empty)
	ClearCmd        bool     // unset the base cmd (when Cmd is empty)
	OnBuild         []string // append newly authored downstream triggers (never executed here)
	Author          string   // MAINTAINER: the config's top-level "author"
}

// Mutate returns img with the config changes applied. Layers are unchanged.
func Mutate(img v1.Image, c ConfigChange) (v1.Image, error) {
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	cf = cf.DeepCopy()
	cfg := cf.Config

	for _, kv := range c.Env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("env %q: want KEY=VALUE", kv)
		}
		replaced := false
		for i, old := range cfg.Env {
			if strings.HasPrefix(old, k+"=") {
				cfg.Env[i], replaced = kv, true
				break
			}
		}
		if !replaced {
			cfg.Env = append(cfg.Env, kv)
		}
	}
	if len(c.Labels) > 0 && cfg.Labels == nil {
		cfg.Labels = map[string]string{}
	}
	for k, v := range c.Labels {
		cfg.Labels[k] = v
	}
	if c.User != "" {
		cfg.User = c.User
	}
	if c.Workdir != "" {
		cfg.WorkingDir = c.Workdir
	}
	if len(c.Entrypoint) > 0 || c.ClearEntrypoint {
		cfg.Entrypoint = append([]string(nil), c.Entrypoint...)
	}
	if len(c.Cmd) > 0 || c.ClearCmd {
		cfg.Cmd = append([]string(nil), c.Cmd...)
	}
	if len(c.ExposedPorts) > 0 && cfg.ExposedPorts == nil {
		cfg.ExposedPorts = map[string]struct{}{}
	}
	for _, p := range c.ExposedPorts {
		if !strings.Contains(p, "/") {
			p += "/tcp"
		}
		cfg.ExposedPorts[p] = struct{}{}
	}
	if len(c.Volumes) > 0 && cfg.Volumes == nil {
		cfg.Volumes = map[string]struct{}{}
	}
	for _, v := range c.Volumes {
		cfg.Volumes[v] = struct{}{}
	}
	if c.StopSignal != "" {
		cfg.StopSignal = c.StopSignal
	}
	if len(c.Shell) > 0 {
		cfg.Shell = append([]string(nil), c.Shell...)
	}
	if c.Healthcheck != nil {
		cfg.Healthcheck = c.Healthcheck
	}
	if len(c.OnBuild) > 0 {
		cfg.OnBuild = append(cfg.OnBuild, c.OnBuild...)
	}
	if c.Author != "" {
		cf.Author = c.Author
	}
	cf.Config = cfg
	return mutate.ConfigFile(img, cf)
}
