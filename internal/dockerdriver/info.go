package dockerdriver

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/d1agnoze/docker-ld-otpl/internal/core"
)

// Info is the container description Docker sends with StartLogging (daemon/logger.Info).
type Info struct {
	Config              map[string]string
	ContainerID         string
	ContainerName       string
	ContainerEntrypoint string
	ContainerArgs       []string
	ContainerImageID    string
	ContainerImageName  string
	ContainerCreated    time.Time
	ContainerEnv        []string
	ContainerLabels     map[string]string
	LogPath             string
	DaemonName          string
}

// Name is the container name without Docker's leading slash.
func (i *Info) Name() string { return strings.TrimPrefix(i.ContainerName, "/") }

var hostname = func() string { h, _ := os.Hostname(); return h }()

// resourceAttrs builds the container's resource: Docker metadata, then the labels and env vars
// picked by the standard labels/labels-regex/env/env-regex options, then service.name.
func resourceAttrs(info *Info) ([]core.Attr, error) {
	var attrs []core.Attr
	add := func(k string, v any) { attrs = append(attrs, core.Attr{Key: k, Value: v}) }

	add("container.id", info.ContainerID)
	add("container.name", info.Name())
	add("container.runtime.name", "docker")
	if info.ContainerImageName != "" {
		name, tags := splitImage(info.ContainerImageName)
		add("container.image.name", name)
		if len(tags) > 0 {
			add("container.image.tags", tags)
		}
	}
	if info.ContainerImageID != "" {
		add("container.image.id", info.ContainerImageID)
	}
	if hostname != "" {
		add("host.name", hostname)
	}

	labels, err := pick(info.Config["labels"], info.Config["labels-regex"], info.ContainerLabels)
	if err != nil {
		return nil, fmt.Errorf("labels-regex: %w", err)
	}
	env := map[string]string{}
	for _, kv := range info.ContainerEnv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	envs, err := pick(info.Config["env"], info.Config["env-regex"], env)
	if err != nil {
		return nil, fmt.Errorf("env-regex: %w", err)
	}
	for _, k := range sortedKeys(labels) {
		add("container.label."+k, labels[k])
	}
	for _, k := range sortedKeys(envs) {
		add("container.env."+k, envs[k])
	}

	service := info.ContainerLabels["com.docker.compose.service"]
	if service == "" {
		service = info.Name()
	}
	add("service.name", service)
	return attrs, nil
}

// pick selects the entries of m named in the comma-separated list or matching the regex.
func pick(list, re string, m map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range strings.Split(list, ",") {
		if k = strings.TrimSpace(k); k != "" {
			if v, ok := m[k]; ok {
				out[k] = v
			}
		}
	}
	if re != "" {
		r, err := regexp.Compile(re)
		if err != nil {
			return nil, err
		}
		for k, v := range m {
			if r.MatchString(k) {
				out[k] = v
			}
		}
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// splitImage splits "registry:5000/app:1.2" into "registry:5000/app" and ["1.2"].
// A digest reference keeps no tag.
func splitImage(ref string) (string, []string) {
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		return ref[:i], nil
	}
	slash := strings.LastIndexByte(ref, '/')
	if c := strings.LastIndexByte(ref, ':'); c > slash {
		return ref[:c], []string{ref[c+1:]}
	}
	return ref, nil
}
