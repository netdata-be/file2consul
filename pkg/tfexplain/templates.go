package tfexplain

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// templateRef is an attribute path a template interpolates.
type templateRef struct {
	Path []string
	File string // template file, relative to the module directory
}

// validation is a validation block of a variable: the attribute paths its
// condition reads and its error message.
type validation struct {
	Paths   [][]string
	Message string
}

func decodeValidation(b *hcl.Block, name string) validation {
	var out validation
	attrs, _ := b.Body.JustAttributes()
	if c, ok := attrs["condition"]; ok {
		for _, tr := range c.Expr.Variables() {
			if n, path, ok := splitVarTraversal(tr); ok && n == name && len(path) > 0 {
				out.Paths = append(out.Paths, path)
			}
		}
	}
	if m, ok := attrs["error_message"]; ok {
		if val, d := m.Expr.Value(nil); !d.HasErrors() && val.Type() == cty.String && val.IsKnown() && !val.IsNull() {
			out.Message = strings.TrimSpace(val.AsString())
		}
	}
	return out
}

// collectTemplates records locals and templatefile() calls of a file; they
// are resolved once all files of the module are read.
func (cfg *config) collectTemplates(body *hclsyntax.Body) {
	for _, b := range body.Blocks {
		if b.Type == "locals" {
			for name, attr := range b.Body.Attributes {
				cfg.locals[name] = attr.Expr
			}
		}
	}
	hclsyntax.VisitAll(body, func(n hclsyntax.Node) hcl.Diagnostics {
		if call, ok := n.(*hclsyntax.FunctionCallExpr); ok && call.Name == "templatefile" && len(call.Args) == 2 {
			cfg.templateCalls = append(cfg.templateCalls, call)
		}
		return nil
	})
}

var (
	templateInterp = regexp.MustCompile(`[$%]\{([^}]*)\}`)
	templateIdent  = `[A-Za-z_][A-Za-z0-9_-]*`
)

// resolveTemplates reads the templates of templatefile() calls whose
// variables map to module variables (var = var.settings, local.settings,
// merge(var.settings, {...})) and records the attribute paths they
// interpolate in TemplateRefs.
func (cfg *config) resolveTemplates() {
	ctx := &hcl.EvalContext{Variables: map[string]cty.Value{
		"path": cty.ObjectVal(map[string]cty.Value{
			"module": cty.StringVal(cfg.Dir), "root": cty.StringVal(cfg.Dir), "cwd": cty.StringVal(cfg.Dir),
		}),
	}}
	for _, call := range cfg.templateCalls {
		pv, d := call.Args[0].Value(ctx)
		if d.HasErrors() || pv.Type() != cty.String || !pv.IsKnown() || pv.IsNull() {
			continue
		}
		file := pv.AsString()
		if !filepath.IsAbs(file) && !strings.HasPrefix(file, cfg.Dir) {
			file = filepath.Join(cfg.Dir, file)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		obj, ok := call.Args[1].(*hclsyntax.ObjectConsExpr)
		if !ok {
			continue
		}
		rel, _ := filepath.Rel(cfg.Dir, file)
		for _, item := range obj.Items {
			key := hcl.ExprAsKeyword(item.KeyExpr)
			if key == "" {
				continue
			}
			targets := cfg.resolveVars(item.ValueExpr, 0)
			if len(targets) == 0 {
				continue
			}
			ref := regexp.MustCompile(`(?:^|[^\w.])` + regexp.QuoteMeta(key) + `((?:\.` + templateIdent + `)+)`)
			// Values compared with null in a directive (%{ if x != null })
			// are optional on purpose: the template handles null.
			guarded := map[string]bool{}
			var used []string
			for _, m := range templateInterp.FindAllStringSubmatch(string(data), -1) {
				checksNull := strings.HasPrefix(m[0], "%") && strings.Contains(m[1], "null")
				for _, r := range ref.FindAllStringSubmatch(m[1], -1) {
					if checksNull {
						guarded[r[1]] = true
					} else {
						used = append(used, r[1])
					}
				}
			}
			for _, u := range used {
				if guarded[u] {
					continue
				}
				for _, t := range targets {
					path := append(append([]string(nil), t.path...), strings.Split(strings.TrimPrefix(u, "."), ".")...)
					cfg.TemplateRefs[t.name] = append(cfg.TemplateRefs[t.name], templateRef{Path: path, File: filepath.ToSlash(rel)})
				}
			}
		}
	}
}

type varPath struct {
	name string
	path []string
}

// resolveVars follows an expression to the variable attribute paths it
// can come from: var.x.a, local.l.a (local l = var.x), and every argument
// of merge(var.global, var.settings). A path that does not exist in a
// variable is ignored later, so listing all candidates is safe.
func (cfg *config) resolveVars(expr hclsyntax.Expression, depth int) []varPath {
	if depth > 5 {
		return nil
	}
	switch e := expr.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		tr := e.Traversal
		switch tr.RootName() {
		case "var":
			if name, path, ok := splitVarTraversal(tr); ok {
				return []varPath{{name, path}}
			}
		case "local":
			if len(tr) < 2 {
				return nil
			}
			l, ok := tr[1].(hcl.TraverseAttr)
			if !ok {
				return nil
			}
			lexpr, ok := cfg.locals[l.Name]
			if !ok {
				return nil
			}
			var rest []string
			for _, step := range tr[2:] {
				a, isAttr := step.(hcl.TraverseAttr)
				if !isAttr {
					break
				}
				rest = append(rest, a.Name)
			}
			var out []varPath
			for _, t := range cfg.resolveVars(lexpr, depth+1) {
				out = append(out, varPath{t.name, append(slices.Clone(t.path), rest...)})
			}
			return out
		}
	case *hclsyntax.FunctionCallExpr:
		if e.Name == "merge" {
			var out []varPath
			for _, a := range e.Args {
				out = append(out, cfg.resolveVars(a, depth+1)...)
			}
			return out
		}
	}
	return nil
}
