package tfexplain

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// consulPathKey is the metadata key consul_to_json adds at every object level.
const consulPathKey = "_consul_path"

// valueSource is one place that can set root variables.
type valueSource struct {
	Kind   string // KindEnv, KindFile or KindConsul (a file holding Consul values)
	Name   string // TF_VAR_x (env) or file name
	Values map[string]cty.Value
	// Raw holds TF_VAR_ strings, parsed later once the variable type is known.
	Raw map[string]string
}

// sourceSet holds all value sources in precedence order (lowest first) plus the
// Consul key of every tracked output path ("var/a/b").
type sourceSet struct {
	Sources    []*valueSource
	ConsulKeys map[string]string
}

// loadSources reads the environment and the tfvars files of dir, in
// Terraform/OpenTofu precedence order.
func loadSources(dir string, opts Options) (*sourceSet, error) {
	set := &sourceSet{ConsulKeys: map[string]string{}}

	env := &valueSource{Kind: KindEnv, Name: "environment", Raw: map[string]string{}}
	for _, kv := range opts.Env {
		k, v, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, "TF_VAR_") && len(k) > len("TF_VAR_") {
			env.Raw[strings.TrimPrefix(k, "TF_VAR_")] = v
		}
	}
	set.Sources = append(set.Sources, env)

	var files []string
	for _, name := range []string{"terraform.tfvars", "terraform.tfvars.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			files = append(files, filepath.Join(dir, name))
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var auto []string
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() && (strings.HasSuffix(n, ".auto.tfvars") || strings.HasSuffix(n, ".auto.tfvars.json")) {
			auto = append(auto, n)
		}
	}
	sort.Strings(auto)
	for _, n := range auto {
		files = append(files, filepath.Join(dir, n))
	}
	files = append(files, opts.VarFiles...)

	var flat map[string]string
	if opts.ConsulPathFile != "" {
		b, err := os.ReadFile(opts.ConsulPathFile)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &flat); err != nil {
			return nil, fmt.Errorf("%s: %w", opts.ConsulPathFile, err)
		}
	}

	parser := hclparse.NewParser()
	var fileSources []*valueSource
	found := false
	for _, path := range files {
		src, err := readTFVars(parser, path)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(path, ".json") && isConsulSource(src, filepath.Base(path)) {
			src.Kind = KindConsul
			collectConsulKeys(cty.ObjectVal(src.Values), "", set.ConsulKeys)
			found = true
		}
		fileSources = append(fileSources, src)
	}
	if !found && flat != nil {
		// No file is recognisably the Consul one: with a flat key file, the
		// JSON --var-files sharing top-level keys with it are.
		offset := len(fileSources) - len(opts.VarFiles)
		for j, path := range opts.VarFiles {
			if src := fileSources[offset+j]; strings.HasSuffix(path, ".json") && sharesKeys(src, flat) {
				src.Kind = KindConsul
			}
		}
	}
	set.Sources = append(set.Sources, fileSources...)
	for k, v := range flat {
		set.ConsulKeys[k] = v
	}
	return set, nil
}

func readTFVars(parser *hclparse.Parser, path string) (*valueSource, error) {
	var f *hcl.File
	var diags hcl.Diagnostics
	if strings.HasSuffix(path, ".json") {
		f, diags = parser.ParseJSONFile(path)
	} else {
		f, diags = parser.ParseHCLFile(path)
	}
	if diags.HasErrors() {
		return nil, diags
	}
	attrs, diags := f.Body.JustAttributes()
	if diags.HasErrors() {
		return nil, diags
	}
	src := &valueSource{Kind: KindFile, Name: filepath.Base(path), Values: map[string]cty.Value{}}
	for name, attr := range attrs {
		val, diags := attr.Expr.Value(nil)
		if diags.HasErrors() {
			return nil, diags
		}
		src.Values[name] = val
	}
	return src, nil
}

// isConsulSource tells whether a tfvars JSON file holds the Consul values: it
// is named consul.auto.tfvars.json or contains _consul_path maps.
func isConsulSource(src *valueSource, base string) bool {
	if base == "consul.auto.tfvars.json" {
		return true
	}
	if _, ok := src.Values[consulPathKey]; ok {
		return true
	}
	for _, v := range src.Values {
		if v.Type().IsObjectType() && v.Type().HasAttribute(consulPathKey) {
			return true
		}
	}
	return false
}

// sharesKeys reports whether a top-level variable of src appears in flat.
func sharesKeys(src *valueSource, flat map[string]string) bool {
	for name := range src.Values {
		for k := range flat {
			if k == name || strings.HasPrefix(k, name+"/") {
				return true
			}
		}
	}
	return false
}

// collectConsulKeys flattens the inline _consul_path maps of val into keys.
func collectConsulKeys(val cty.Value, prefix string, keys map[string]string) {
	if !isObjectLike(val) {
		return
	}
	for name, child := range val.AsValueMap() {
		if name == consulPathKey {
			if isObjectLike(child) {
				for k, v := range child.AsValueMap() {
					if v.Type() == cty.String && v.IsKnown() && !v.IsNull() {
						keys[prefix+k] = v.AsString()
					}
				}
			}
			continue
		}
		collectConsulKeys(child, prefix+name+"/", keys)
	}
}

// envValue converts a TF_VAR_ string like Terraform: raw string for primitive
// or untyped variables, an HCL expression otherwise.
func envValue(raw string, v *variable) (cty.Value, error) {
	if v == nil || !v.Typed || v.Primitive {
		return cty.StringVal(raw), nil
	}
	expr, diags := hclsyntax.ParseExpression([]byte(raw), "TF_VAR_"+v.Name, hcl.InitialPos)
	if diags.HasErrors() {
		return cty.NilVal, diags
	}
	val, diags := expr.Value(nil)
	if diags.HasErrors() {
		return cty.NilVal, diags
	}
	return val, nil
}

// isObjectLike reports whether val is a known, non-null object or map.
func isObjectLike(val cty.Value) bool {
	if val == cty.NilVal || !val.IsKnown() || val.IsNull() {
		return false
	}
	ty := val.Type()
	return ty.IsObjectType() || ty.IsMapType()
}
