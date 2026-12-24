// Package pluginreg holds the plugins compiled into this program, by slot and name. Package plugin fills it.
package pluginreg

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Slots are the variables HINDSIGHT_API_<slot>_EXTENSION that can name a plugin.
const (
	Tenant             = "TENANT"
	LLMRequest         = "LLM_REQUEST"
	MemoryDefense      = "MEMORY_DEFENSE"
	HTTP               = "HTTP"
	MCP                = "MCP"
	OperationValidator = "OPERATION_VALIDATOR"
)

var (
	mu    sync.RWMutex
	slots = map[string]map[string]any{}
)

// Add registers the constructor of a plugin. Like database/sql.Register it panics on a repeated name.
func Add(slot, name string, constructor any) {
	mu.Lock()
	defer mu.Unlock()
	if name == "" {
		panic("plugin: a plugin needs a name")
	}
	if _, ok := slots[slot][name]; ok {
		panic(fmt.Sprintf("plugin: two %s plugins are named %q", slot, name))
	}
	if slots[slot] == nil {
		slots[slot] = map[string]any{}
	}
	slots[slot][name] = constructor
}

// Get is the constructor registered under name, nil without one.
func Get(slot, name string) any {
	mu.RLock()
	defer mu.RUnlock()
	return slots[slot][name]
}

// Names are the plugins of a slot, sorted.
func Names(slot string) []string {
	mu.RLock()
	defer mu.RUnlock()
	return slices.Sorted(maps.Keys(slots[slot]))
}

const prefix = "HINDSIGHT_API_"

// Env is the variable that names the plugin of a slot.
func Env(slot string) string { return prefix + slot + "_EXTENSION" }

// Settings are the variables with the slot's prefix but the one that names the plugin, which is selected. The later of
// two equal names wins.
func Settings(environ []string, slot string) (selected string, settings map[string]string) {
	settings = map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if k == Env(slot) {
			selected = v
		} else if name, ok := strings.CutPrefix(k, prefix+slot+"_"); ok {
			settings[strings.ToLower(name)] = v
		}
	}
	return selected, settings
}
