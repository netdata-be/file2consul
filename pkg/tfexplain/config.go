package tfexplain

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// maxModuleDepth bounds recursion into nested local modules.
const maxModuleDepth = 10

// config is a parsed module directory.
type config struct {
	Dir       string
	Variables map[string]*variable
	Calls     []*moduleCall
	// Refs holds, per variable name, the attribute paths referenced by
	// expressions (var.X.a.b gives ["a","b"]; var.X alone gives an empty path).
	// Pure var traversals used as module arguments are in Calls instead.
	Refs     map[string][][]string
	Warnings []string

	// TemplateRefs holds, per variable name, the attribute paths that
	// templatefile() templates interpolate (var = local.settings, with
	// ${var.service.auth.allowed_issuers} in the template).
	TemplateRefs map[string][]templateRef

	locals        map[string]hclsyntax.Expression
	templateCalls []*hclsyntax.FunctionCallExpr
}

type variable struct {
	Name        string
	Type        cty.Type // cty.DynamicPseudoType when untyped or "any"
	Typed       bool
	Defaults    *typeexpr.Defaults
	Default     cty.Value // cty.NilVal when there is no default
	Sensitive   bool
	Nullable    bool
	Description string
	Validations []validation
	Primitive   bool // type is a primitive type: TF_VAR_ values are raw strings
	hasDefault  bool
}

type moduleCall struct {
	Name      string
	Source    string
	Local     bool
	Config    *config // nil for remote or unreadable sources
	CountExpr hcl.Expression
	CountKind string // "count" or "for_each"
	CountSrc  string
	Args      []*moduleArg
}

type moduleArg struct {
	Name string
	Var  string   // root variable name when the expression is var.X[.path]
	Path []string // attribute path below Var
	Expr hcl.Expression
}

// metaArgs are module block arguments that are not input variables.
var metaArgs = map[string]bool{
	"source": true, "version": true, "count": true, "for_each": true,
	"providers": true, "depends_on": true,
}

var fileSchema = &hcl.BodySchema{
	Blocks: []hcl.BlockHeaderSchema{
		{Type: "variable", LabelNames: []string{"name"}},
		{Type: "module", LabelNames: []string{"name"}},
	},
}

var variableSchema = &hcl.BodySchema{
	Attributes: []hcl.AttributeSchema{
		{Name: "type"}, {Name: "default"}, {Name: "sensitive"}, {Name: "nullable"},
		{Name: "description"}, {Name: "ephemeral"},
	},
	Blocks: []hcl.BlockHeaderSchema{{Type: "validation"}},
}

// configFiles lists the configuration files of dir. OpenTofu x.tofu replaces
// x.tf and x.tofu.json replaces x.tf.json.
func configFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	present := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			present[e.Name()] = true
		}
	}
	var files []string
	for name := range present {
		switch {
		case strings.HasSuffix(name, ".tofu"), strings.HasSuffix(name, ".tofu.json"):
			files = append(files, name)
		case strings.HasSuffix(name, ".tf"):
			if !present[strings.TrimSuffix(name, ".tf")+".tofu"] {
				files = append(files, name)
			}
		case strings.HasSuffix(name, ".tf.json"):
			if !present[strings.TrimSuffix(name, ".tf.json")+".tofu.json"] {
				files = append(files, name)
			}
		}
	}
	sort.Strings(files)
	return files, nil
}

// loadConfig parses the module in dir and, recursively, its local child modules.
func loadConfig(dir string, depth int) (*config, error) {
	files, err := configFiles(dir)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s: no .tf or .tofu files found", dir)
	}
	cfg := &config{Dir: dir, Variables: map[string]*variable{}, Refs: map[string][][]string{},
		TemplateRefs: map[string][]templateRef{}, locals: map[string]hclsyntax.Expression{}}
	parser := hclparse.NewParser()
	for _, name := range files {
		path := filepath.Join(dir, name)
		var f *hcl.File
		var diags hcl.Diagnostics
		if strings.HasSuffix(name, ".json") {
			f, diags = parser.ParseJSONFile(path)
		} else {
			f, diags = parser.ParseHCLFile(path)
		}
		if diags.HasErrors() {
			return nil, diags
		}
		if err := cfg.addFile(f, name, depth); err != nil {
			return nil, err
		}
	}
	cfg.resolveTemplates()
	return cfg, nil
}

func (cfg *config) addFile(f *hcl.File, name string, depth int) error {
	content, _, diags := f.Body.PartialContent(fileSchema)
	if diags.HasErrors() {
		return diags
	}
	for _, b := range content.Blocks {
		switch b.Type {
		case "variable":
			v, err := decodeVariable(b)
			if err != nil {
				return err
			}
			cfg.Variables[v.Name] = v
		case "module":
			mc, err := cfg.decodeModule(b, depth)
			if err != nil {
				return err
			}
			cfg.Calls = append(cfg.Calls, mc)
		}
	}
	if body, ok := f.Body.(*hclsyntax.Body); ok {
		cfg.scanBody(body, true)
		cfg.collectTemplates(body)
	} else {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: references in JSON configuration are not scanned", filepath.Join(cfg.Dir, name)))
	}
	return nil
}

func decodeVariable(b *hcl.Block) (*variable, error) {
	v := &variable{Name: b.Labels[0], Type: cty.DynamicPseudoType, Nullable: true}
	content, _, diags := b.Body.PartialContent(variableSchema)
	if diags.HasErrors() {
		return nil, diags
	}
	if attr, ok := content.Attributes["type"]; ok {
		ty, defs, diags := typeexpr.TypeConstraintWithDefaults(attr.Expr)
		if diags.HasErrors() {
			return nil, diags
		}
		v.Type, v.Defaults, v.Typed = ty, defs, true
		v.Primitive = ty.IsPrimitiveType()
	}
	if attr, ok := content.Attributes["default"]; ok {
		val, diags := attr.Expr.Value(nil)
		if diags.HasErrors() {
			return nil, diags
		}
		v.Default, v.hasDefault = val, true
	}
	for _, b := range content.Blocks {
		if b.Type == "validation" {
			v.Validations = append(v.Validations, decodeValidation(b, v.Name))
		}
	}
	if attr, ok := content.Attributes["description"]; ok {
		if val, d := attr.Expr.Value(nil); !d.HasErrors() && val.Type() == cty.String && val.IsKnown() && !val.IsNull() {
			v.Description = val.AsString()
		}
	}
	for _, flag := range []struct {
		name string
		dst  *bool
	}{{"sensitive", &v.Sensitive}, {"nullable", &v.Nullable}} {
		if attr, ok := content.Attributes[flag.name]; ok {
			val, diags := attr.Expr.Value(nil)
			if diags.HasErrors() {
				return nil, diags
			}
			if val.Type() == cty.Bool && val.IsKnown() && !val.IsNull() {
				*flag.dst = val.True()
			}
		}
	}
	return v, nil
}

func (cfg *config) decodeModule(b *hcl.Block, depth int) (*moduleCall, error) {
	mc := &moduleCall{Name: b.Labels[0]}
	attrs, diags := b.Body.JustAttributes()
	if diags.HasErrors() {
		// Module blocks have no nested blocks in practice; fall back to
		// what could be decoded.
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("module %q: %s", mc.Name, diags.Error()))
	}
	names := make([]string, 0, len(attrs))
	for n := range attrs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		attr := attrs[n]
		switch n {
		case "source":
			val, d := attr.Expr.Value(nil)
			if d.HasErrors() || val.Type() != cty.String || val.IsNull() {
				return nil, fmt.Errorf("module %q: source must be a literal string", mc.Name)
			}
			mc.Source = val.AsString()
		case "count", "for_each":
			mc.CountExpr, mc.CountKind = attr.Expr, n
			mc.CountSrc = exprSource(attr.Expr)
		}
		if metaArgs[n] {
			continue
		}
		arg := &moduleArg{Name: n, Expr: attr.Expr}
		if name, path, ok := varTraversal(attr.Expr); ok {
			arg.Var, arg.Path = name, path
		}
		mc.Args = append(mc.Args, arg)
	}
	if strings.HasPrefix(mc.Source, "./") || strings.HasPrefix(mc.Source, "../") {
		mc.Local = true
		if depth < maxModuleDepth {
			child, err := loadConfig(filepath.Join(cfg.Dir, filepath.FromSlash(mc.Source)), depth+1)
			if err != nil {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("module %q: %v", mc.Name, err))
			} else {
				mc.Config = child
				cfg.Warnings = append(cfg.Warnings, child.Warnings...)
			}
		}
	}
	return mc, nil
}

// exprSource returns the source text of an expression when available.
func exprSource(expr hcl.Expression) string {
	r := expr.Range()
	if src, err := os.ReadFile(r.Filename); err == nil && r.End.Byte <= len(src) {
		return string(r.SliceBytes(src))
	}
	return ""
}

// varTraversal reports whether expr is exactly var.X[.a.b...].
func varTraversal(expr hcl.Expression) (string, []string, bool) {
	tr, diags := hcl.AbsTraversalForExpr(expr)
	if diags.HasErrors() {
		return "", nil, false
	}
	name, path, ok := splitVarTraversal(tr)
	if !ok || len(path) < len(tr)-2 {
		// Index steps that are not attribute names (e.g. [0]) make the
		// argument something other than a plain attribute subtree.
		return "", nil, false
	}
	return name, path, true
}

// splitVarTraversal splits var.X.a["b"][0].c into ("X", ["a","b"]); the path
// stops at the first numeric index.
func splitVarTraversal(tr hcl.Traversal) (string, []string, bool) {
	if len(tr) < 2 || tr.RootName() != "var" {
		return "", nil, false
	}
	first, ok := tr[1].(hcl.TraverseAttr)
	if !ok {
		return "", nil, false
	}
	var path []string
	for _, step := range tr[2:] {
		switch s := step.(type) {
		case hcl.TraverseAttr:
			path = append(path, s.Name)
		case hcl.TraverseIndex:
			if s.Key.Type() != cty.String || s.Key.IsNull() || !s.Key.IsKnown() {
				return first.Name, path, true
			}
			path = append(path, s.Key.AsString())
		default:
			return first.Name, path, true
		}
	}
	return first.Name, path, true
}

// scanBody records every var.X... reference in body, except in variable
// blocks and except pure var traversals passed as module arguments.
func (cfg *config) scanBody(body *hclsyntax.Body, top bool) {
	for _, attr := range body.Attributes {
		cfg.scanExpr(attr.Expr)
	}
	for _, b := range body.Blocks {
		if top && b.Type == "variable" {
			continue
		}
		if top && b.Type == "module" {
			for name, attr := range b.Body.Attributes {
				if !metaArgs[name] {
					if _, _, ok := varTraversal(attr.Expr); ok {
						continue
					}
				}
				cfg.scanExpr(attr.Expr)
			}
			cfg.scanBody(&hclsyntax.Body{Blocks: b.Body.Blocks}, false)
			continue
		}
		cfg.scanBody(b.Body, false)
	}
}

func (cfg *config) scanExpr(expr hcl.Expression) {
	for _, tr := range expr.Variables() {
		if name, path, ok := splitVarTraversal(tr); ok {
			cfg.Refs[name] = append(cfg.Refs[name], path)
		}
	}
}
