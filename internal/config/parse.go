package config

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type strInt struct {
	K string
	V int
}

func ptr[T any](v T) *T { return &v }

func (p *parser) env(name string) *string {
	p.read[name] = true
	if x, ok := strings.CutPrefix(name, embeddingsPrefix); ok && p.side != "" {
		if v, ok := p.vars[p.side+x]; ok {
			return &v
		}
	}
	if v, ok := p.vars[name]; ok {
		return &v
	}
	return nil
}

func (p *parser) envOr(name, def string) string {
	if v := p.env(name); v != nil {
		return *v
	}
	return def
}

func (p *parser) pyInt(s string) int {
	if p.failed() {
		return 0
	}
	n, err := parsePyInt(s)
	if err != nil {
		p.fail(err.Error())
	}
	return n
}

func (p *parser) pyFloat(s string) float64 {
	if p.failed() {
		return 0
	}
	f, err := parsePyFloat(s)
	if err != nil {
		p.fail(err.Error())
	}
	return f
}

func (p *parser) intEnv(name string, def int) int {
	if v := p.env(name); v != nil {
		return p.pyInt(*v)
	}
	return def
}

func (p *parser) floatEnv(name string, def float64) float64 {
	if v := p.env(name); v != nil {
		return p.pyFloat(*v)
	}
	return def
}

// jsonLoads parses a JSON env value and keeps it as compact text; null gives nil.
func (p *parser) jsonLoads(s string) JSON {
	if p.failed() {
		return nil
	}
	v, err := decodeJSON(s)
	if err != nil {
		p.failErr(err)
		return nil
	}
	return v
}

var nonStandardJSONRe = regexp.MustCompile(`-?Infinity|NaN`)

// decodeJSON parses one JSON document with surrounding whitespace; null gives nil.
func decodeJSON(s string) (JSON, error) {
	trimmed := strings.Trim(s, " \t\n\r")
	if trimmed == "" {
		return nil, cfgErr("Expecting value: line 1 column %d (char %d)", len(s)+1, len(s))
	}
	if !json.Valid([]byte(trimmed)) {
		if json.Valid(nonStandardJSONRe.ReplaceAll([]byte(trimmed), []byte("0"))) {
			return nil, &UnsupportedError{Msg: "NaN/Infinity in a JSON value: " + pyRepr(s)}
		}
		return nil, fmt.Errorf("invalid JSON: %s", pyRepr(s))
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(trimmed)); err != nil {
		return nil, err
	}
	if buf.String() == "null" {
		return nil, nil
	}
	return JSON(buf.Bytes()), nil
}

func inStrs(s string, set ...string) bool { return slices.Contains(set, s) }

func orStr(a *string, b string) string {
	if a != nil && *a != "" {
		return *a
	}
	return b
}

func orNone(a *string) *string {
	if a != nil && *a != "" {
		return a
	}
	return nil
}

func orOptStr(a, b *string) *string {
	if a != nil && *a != "" {
		return a
	}
	return b
}

// jsonTruthy is false for null, false, 0, "", [] and {}.
func jsonTruthy(v JSON) bool {
	switch s := string(v); s {
	case "", "null", "false", "0", `""`, "[]", "{}":
		return false
	default:
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f != 0
		}
		return true
	}
}

func orJSON(a, b JSON) JSON {
	if jsonTruthy(a) {
		return a
	}
	return b
}

func orNoneList(l []string) *[]string {
	if len(l) > 0 {
		return &l
	}
	return nil
}

func splitStrip(s, sep string) []string {
	out := []string{}
	for _, part := range strings.Split(s, sep) {
		if t := pyStrip(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func splitStripLower(s, sep string) []string {
	return lowerAll(splitStrip(s, sep))
}

func lowerAll(l []string) []string {
	out := make([]string, len(l))
	for i, s := range l {
		out[i] = pyLower(s)
	}
	return out
}

func (p *parser) parseStrList(s string) []string { return splitStrip(s, ",") }

func (p *parser) envStrList(name string) *[]string {
	if v := p.env(name); v != nil && *v != "" {
		l := splitStrip(*v, ",")
		return &l
	}
	return nil
}

func (p *parser) parseBooleanEnv(name string, def bool) bool {
	raw := p.env(name)
	if raw == nil {
		return def
	}
	switch pyLower(pyStrip(*raw)) {
	case "true", "1":
		return true
	case "false", "0":
		return false
	}
	p.fail(fmt.Sprintf("Invalid %s value %s: expected true, false, 1, or 0", name, pyRepr(*raw)))
	return false
}

func (p *parser) parseFloatEnv(name string, def float64) float64 {
	raw := pyStrip(p.envOr(name, ""))
	if raw == "" {
		return def
	}
	f, err := parsePyFloat(raw)
	if err != nil {
		return def
	}
	return f
}

func (p *parser) parseTristateBool(name string, raw *string) *bool {
	if raw == nil || pyStrip(*raw) == "" {
		return nil
	}
	switch pyLower(pyStrip(*raw)) {
	case "true", "1":
		return ptr(true)
	case "false", "0":
		return ptr(false)
	}
	p.fail(fmt.Sprintf("Invalid %s value %s: expected true, false, 1, or 0", name, pyRepr(*raw)))
	return nil
}

func (p *parser) intOrFail(name string, raw string) (int, bool) {
	n, err := parsePyInt(raw)
	if err != nil {
		p.fail(fmt.Sprintf("%s must be an integer, got %s", name, pyRepr(raw)))
		return 0, false
	}
	return n, true
}

func (p *parser) parsePositiveInt(name string, raw *string, def int) int {
	if raw == nil || *raw == "" {
		return def
	}
	n, ok := p.intOrFail(name, *raw)
	if ok && n < 1 {
		p.fail(fmt.Sprintf("%s must be >= 1, got %d", name, n))
	}
	return n
}

func (p *parser) parseNonNegativeInt(name string, raw *string, def int) int {
	if raw == nil || *raw == "" {
		return def
	}
	n, ok := p.intOrFail(name, *raw)
	if ok && n < 0 {
		p.fail(fmt.Sprintf("%s must be >= 0, got %d", name, n))
	}
	return n
}

func (p *parser) parseOptionalPositiveInt(name string, raw *string) *int {
	if raw == nil || *raw == "" {
		return nil
	}
	return ptr(p.parsePositiveInt(name, raw, 1))
}

func (p *parser) parseOptionalNonNegativeInt(name string, raw *string) *int {
	if raw == nil || *raw == "" {
		return nil
	}
	return ptr(p.parseNonNegativeInt(name, raw, 0))
}

func (p *parser) parseNonNegativeFloat(name string, raw *string, def float64) float64 {
	if raw == nil || *raw == "" {
		return def
	}
	f, err := parsePyFloat(*raw)
	if err != nil {
		p.fail(fmt.Sprintf("%s must be a number, got %s", name, pyRepr(*raw)))
		return 0
	}
	if f < 0 {
		p.fail(fmt.Sprintf("%s must be >= 0, got %s", name, pyFloatStr(f)))
	}
	return f
}

func (p *parser) parseOptionalChoice(name string, raw *string, allowed ...string) *string {
	if raw == nil || *raw == "" {
		return nil
	}
	norm := pyLower(*raw)
	if !slices.Contains(allowed, norm) {
		p.fail(fmt.Sprintf("%s must be one of %s, got %s", name, strings.Join(allowed, ", "), pyRepr(*raw)))
	}
	return &norm
}

func (p *parser) envInt(name string) *int {
	if v := p.env(name); v != nil && *v != "" {
		return ptr(p.pyInt(*v))
	}
	return nil
}

func (p *parser) envIntOr(name string, def *int) *int {
	if v := p.env(name); v != nil && *v != "" {
		return ptr(p.pyInt(*v))
	}
	return def
}

func (p *parser) envFloat(name string) *float64 {
	if v := p.env(name); v != nil && *v != "" {
		return ptr(p.pyFloat(*v))
	}
	return nil
}

func defaultModelForProvider(provider string) string {
	if m, ok := pyProviderDefaultModels[pyLower(provider)]; ok {
		return m
	}
	return pyDefaultLLMModel
}

func (p *parser) envDefaultModel(providerEnv string) *string {
	if v := p.env(providerEnv); v != nil && *v != "" {
		return ptr(defaultModelForProvider(*v))
	}
	return nil
}

var temperatureOmit = []string{"", "default", "none", "off", "unset"}

func (p *parser) parseTemperature(raw string) *float64 {
	if slices.Contains(temperatureOmit, pyLower(pyStrip(raw))) {
		return nil
	}
	v, err := parsePyFloat(raw)
	if err != nil {
		p.fail(fmt.Sprintf("Invalid LLM temperature %s: must be a number in [0.0, 2.0] or one of ['', 'default', 'none', 'off', 'unset'] to omit it.", pyRepr(raw)))
		return nil
	}
	if !(v >= 0.0 && v <= 2.0) {
		p.fail(fmt.Sprintf("Invalid LLM temperature %s: must be in [0.0, 2.0].", pyFloatStr(v)))
	}
	return &v
}

func (p *parser) resolveOperationTemperature(opEnv string, def float64) *float64 {
	raw := p.env(opEnv)
	if raw == nil {
		raw = p.env(envLLMTemperature)
	}
	if raw == nil {
		return &def
	}
	return p.parseTemperature(*raw)
}

func (p *parser) resolveOperationStrictSchema(opEnv string) bool {
	raw := p.env(opEnv)
	if raw == nil {
		raw = p.env(envLLMStrictSchema)
	}
	if raw == nil {
		return pyDefaultLLMStrictSchema
	}
	return inStrs(pyLower(pyStrip(*raw)), "true", "1")
}

func validateChoice(v string, allowed []string, def string) string {
	if l := pyLower(v); slices.Contains(allowed, l) {
		return l
	}
	return def
}

func (p *parser) validateExtractionMode(m string) string {
	return validateChoice(m, pyRetainExtractionModes, pyDefaultRetainExtractionMode)
}

func (p *parser) validateRecallBudgetFunction(f string) string {
	return validateChoice(f, pyRecallBudgetFunctions, pyDefaultRecallBudgetFunction)
}

func (p *parser) validateRecencyDecayFunction(f string) string {
	return validateChoice(f, pyRecencyDecayFunctions, pyDefaultRecencyDecayFunction)
}

func (p *parser) validateDefaultTimezone(name string) string {
	if !validZoneName(name) {
		return pyDefaultDefaultTimezone
	}
	if _, err := time.LoadLocation(name); err != nil {
		return pyDefaultDefaultTimezone
	}
	return name
}

// validZoneName rejects names time.LoadLocation accepts but an IANA key never is: "", "Local",
// absolute or relative paths.
func validZoneName(name string) bool {
	if name == "" || name == "Local" || strings.HasPrefix(name, "/") || filepath.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || part == "." {
			return false
		}
	}
	return true
}

func (p *parser) parseBankPriority(raw string) BankPriority {
	out := BankPriority{}
	raw = pyStrip(raw)
	if raw == "" {
		return out
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = pyStrip(entry)
		if entry == "" {
			continue
		}
		i := strings.LastIndex(entry, ":")
		if i < 0 {
			p.fail(fmt.Sprintf("Invalid bank priority entry '%s': expected 'bank-pattern:priority'", entry))
			return out
		}
		pattern, prio := pyStrip(entry[:i]), pyStrip(entry[i+1:])
		if pattern == "" {
			p.fail(fmt.Sprintf("Empty bank pattern in entry '%s'", entry))
			return out
		}
		n, err := parsePyInt(prio)
		if err != nil {
			p.fail(fmt.Sprintf("Invalid priority '%s' in entry '%s': must be an integer", prio, entry))
			return out
		}
		if n < 1 {
			p.fail(fmt.Sprintf("Priority must be >= 1, got %d in entry '%s'", n, entry))
			return out
		}
		out = out.set(pattern, n)
	}
	return out
}

func (p *parser) parseObservationScopesEnv(raw *string) JSON {
	if raw == nil || pyStrip(*raw) == "" {
		return nil
	}
	s := pyStrip(*raw)
	if strings.HasPrefix(s, "[") {
		v, err := decodeJSON(s)
		if _, ok := err.(*UnsupportedError); ok {
			p.failErr(err)
			return nil
		}
		if err != nil {
			p.fail(fmt.Sprintf("Invalid %s: invalid JSON: %v", envDefaultObservationScopes, err))
			return nil
		}
		if !isScopeList(v) {
			p.fail(fmt.Sprintf("%s must be one of %s or a list of tag lists (e.g. [[\"topic:*\"]]), got %s",
				envDefaultObservationScopes, strings.Join(pyObservationScopesModes, ", "), s))
			return nil
		}
		return v
	}
	if !slices.Contains(pyObservationScopesModes, s) {
		p.fail(fmt.Sprintf("%s must be one of %s or a list of tag lists (e.g. [[\"topic:*\"]]), got %s",
			envDefaultObservationScopes, strings.Join(pyObservationScopesModes, ", "), pyRepr(s)))
		return nil
	}
	b, _ := json.Marshal(s)
	return JSON(b)
}

func isScopeList(v JSON) bool {
	var scopes [][]string
	if err := json.Unmarshal(v, &scopes); err != nil {
		return false
	}
	var raw []json.RawMessage
	_ = json.Unmarshal(v, &raw)
	for _, r := range raw {
		if string(r) == "null" {
			return false
		}
		var inner []json.RawMessage
		_ = json.Unmarshal(r, &inner)
		for _, t := range inner {
			if len(t) == 0 || t[0] != '"' {
				return false
			}
		}
	}
	return true
}

func (p *parser) parseDefaultBankTemplate(raw *string) JSON {
	if raw == nil || pyStrip(*raw) == "" {
		return nil
	}
	v, err := decodeJSON(*raw)
	if _, ok := err.(*UnsupportedError); ok {
		p.failErr(err)
		return nil
	}
	if err != nil {
		p.fail(fmt.Sprintf("Invalid %s: expected a JSON object, got invalid JSON: %v", envDefaultBankTemplate, err))
		return nil
	}
	if len(v) == 0 || v[0] != '{' {
		p.fail(fmt.Sprintf("Invalid %s: expected a JSON object, got %s", envDefaultBankTemplate, jsonTypeName(v)))
		return nil
	}
	return v
}

func jsonTypeName(v JSON) string {
	if len(v) == 0 {
		return "NoneType"
	}
	switch v[0] {
	case '{':
		return "dict"
	case '[':
		return "list"
	case '"':
		return "str"
	case 't', 'f':
		return "bool"
	}
	if bytes.ContainsAny(v, ".eE") {
		return "float"
	}
	return "int"
}

func (p *parser) admissionInFlightFor(explicit, perCore, workers int) int {
	if explicit > 0 {
		return explicit
	}
	if explicit < 0 {
		return 0
	}
	coresPerWorker := float64(availableCPUCount()) / float64(max(1, workers))
	return max(perCore, int(math.RoundToEven(float64(perCore)*coresPerWorker)))
}

// availableCPUCount is the smallest of the affinity set and the cgroup CPU quota.
func availableCPUCount() int {
	n := runtime.NumCPU()
	if q, ok := cgroupCPUQuota("/proc/self/cgroup", "/sys/fs/cgroup"); ok {
		n = min(n, q)
	}
	return max(1, n)
}

func cgroupCPUQuota(procCgroup, root string) (int, bool) {
	var candidates []string
	if f, err := os.Open(procCgroup); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			parts := strings.SplitN(sc.Text(), ":", 3)
			if len(parts) != 3 || slices.Contains(strings.Split(parts[2], "/"), "..") {
				continue
			}
			switch {
			case parts[1] == "":
				candidates = append(candidates, cgroupAncestors(root, parts[2])...)
			case slices.Contains(strings.Split(parts[1], ","), "cpu"):
				candidates = append(candidates, cgroupAncestors(filepath.Join(root, "cpu"), parts[2])...)
			}
		}
		_ = f.Close()
	}
	candidates = append(candidates, root, filepath.Join(root, "cpu"))
	best, found := 0, false
	for _, dir := range candidates {
		if q, ok := readCPUQuota(dir); ok && (!found || q < best) {
			best, found = q, true
		}
	}
	return best, found
}

func cgroupAncestors(mount, path string) []string {
	var parts []string
	for _, s := range strings.Split(path, "/") {
		if s != "" {
			parts = append(parts, s)
		}
	}
	var out []string
	for i := len(parts); i >= 0; i-- {
		out = append(out, filepath.Join(append([]string{mount}, parts[:i]...)...))
	}
	return out
}

func readCPUQuota(dir string) (int, bool) {
	if b, err := os.ReadFile(filepath.Join(dir, "cpu.max")); err == nil {
		f := strings.Fields(string(b))
		if len(f) >= 2 && f[0] != "max" {
			q, err1 := strconv.Atoi(f[0])
			per, err2 := strconv.Atoi(f[1])
			if err1 == nil && err2 == nil {
				return quotaToCPUs(q, per)
			}
		}
		return 0, false
	}
	qb, err1 := os.ReadFile(filepath.Join(dir, "cpu.cfs_quota_us"))
	pb, err2 := os.ReadFile(filepath.Join(dir, "cpu.cfs_period_us"))
	if err1 != nil || err2 != nil {
		return 0, false
	}
	q, err1 := parsePyInt(string(qb))
	per, err2 := parsePyInt(string(pb))
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return quotaToCPUs(q, per)
}

func quotaToCPUs(quota, period int) (int, bool) {
	if quota > 0 && period > 0 {
		return max(1, quota/period), true
	}
	return 0, false
}
