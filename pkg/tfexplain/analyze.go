package tfexplain

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// analysis holds the state shared while building a Report.
type analysis struct {
	root    *config
	sources *sourceSet
	report  *Report
}

// moduleScope describes the known input values of a module instance.
type moduleScope struct {
	values  map[string]cty.Value         // converted variable values
	origins map[string]map[string]Source // per variable: node origins
	masked  map[string]func([]string) bool
}

func newScope() *moduleScope {
	return &moduleScope{values: map[string]cty.Value{}, origins: map[string]map[string]Source{}, masked: map[string]func([]string) bool{}}
}

// Analyze explains the inputs of the root module in dir.
func Analyze(dir string, opts Options) (*Report, error) {
	root, err := loadConfig(dir, 0)
	if err != nil {
		return nil, err
	}
	sources, err := loadSources(dir, opts)
	if err != nil {
		return nil, err
	}
	a := &analysis{root: root, sources: sources, report: &Report{
		Dir: dir, Variables: []Variable{}, Modules: []Module{}, Unused: []Unused{}, Problems: []Problem{},
		Warnings: root.Warnings,
	}}
	for _, s := range sources.Sources {
		if s.Kind == KindEnv {
			for _, n := range sortedKeys(s.Raw) {
				a.report.Sources = append(a.report.Sources, SourceFile{Kind: KindEnv, Name: "TF_VAR_" + n})
			}
			continue
		}
		a.report.Sources = append(a.report.Sources, SourceFile{Kind: s.Kind, Name: s.Name})
	}
	scope := a.variables()
	a.undeclared()
	a.modules(root, "", scope, false)
	a.summarize()
	return a.report, nil
}

// fileSource is the Source of a value in a tfvars file, with its Consul key
// when the file is the Consul one and the key is known.
func (a *analysis) fileSource(s *valueSource, name string, path []string) Source {
	if s.Kind == KindEnv {
		return Source{Kind: KindEnv, Name: "TF_VAR_" + name}
	}
	if s.Kind == KindConsul {
		if key, ok := a.sources.ConsulKeys[strings.Join(append([]string{name}, path...), "/")]; ok {
			return Source{Kind: KindConsul, Name: s.Name, ConsulKey: key}
		}
	}
	return Source{Kind: KindFile, Name: s.Name}
}

func (a *analysis) variables() *moduleScope {
	scope := newScope()
	for _, name := range sortedKeys(a.root.Variables) {
		if name == consulPathKey {
			continue
		}
		v := a.root.Variables[name]
		masked := func(path []string) bool {
			return v.Sensitive || (name == "vault" && len(path) > 0 && path[len(path)-1] == "token")
		}
		rv := Variable{Name: name, Type: variableType(v), Sensitive: v.Sensitive, Attrs: []Attr{}}

		// Find the winning source; earlier setters are shadowed.
		var winner *valueSource
		var val cty.Value
		for _, s := range a.sources.Sources {
			var sv cty.Value
			if s.Kind == KindEnv {
				raw, ok := s.Raw[name]
				if !ok {
					continue
				}
				parsed, err := envValue(raw, v)
				if err != nil {
					a.problem(Problem{Kind: ProblemType, Variable: name, Message: "TF_VAR_" + name + ": " + err.Error()})
					continue
				}
				sv = parsed
			} else {
				var ok bool
				if sv, ok = s.Values[name]; !ok {
					continue
				}
			}
			if winner != nil {
				rv.Shadowed = append(rv.Shadowed, a.fileSource(winner, name, nil))
			}
			winner, val = s, sv
		}

		var def *Source
		switch {
		case winner != nil && !(val.IsNull() && !v.Nullable && v.hasDefault):
			rv.Status, rv.Source = StatusSet, a.fileSource(winner, name, nil)
		case v.hasDefault:
			val = v.Default
			def = &Source{Kind: KindDefault, Name: "variable default"}
			rv.Status, rv.Source = StatusDefault, *def
		default:
			rv.Status, rv.Source = StatusMissing, Source{Kind: KindNone}
			a.problem(Problem{Kind: ProblemMissing, Variable: name, Message: "required variable is not set"})
			a.report.Variables = append(a.report.Variables, rv)
			continue
		}

		w := newWalker(func(path []string) Source { return a.fileSource(winner, name, path) }, masked)
		w.walk(nil, val, v.Type, v.Defaults, def, false)

		converted, err := convertValue(val, v)
		a.collectProblems(w, "", name, err)
		setUsage(w, a.root, name)
		if w.attrs != nil {
			rv.Attrs = w.attrs
		}
		a.report.Variables = append(a.report.Variables, rv)
		a.collectUnused(name, w)
		if err == nil {
			scope.values[name] = converted
			scope.origins[name] = w.origins
			scope.masked[name] = masked
		}
	}
	return scope
}

// setUsage fills in the usage of every attr the walker explained.
func setUsage(w *walker, cfg *config, name string) {
	for i := range w.attrs {
		if w.attrs[i].Status == StatusDropped {
			w.attrs[i].Usage = UsageDropped
			continue
		}
		w.attrs[i].Usage, w.attrs[i].UsageDetail = usage(cfg, name, w.paths[i], 0)
	}
}

// convertValue applies optional defaults and converts val to the declared type.
func convertValue(val cty.Value, v *variable) (cty.Value, error) {
	if !v.Typed {
		return val, nil
	}
	if v.Defaults != nil {
		val = v.Defaults.Apply(val)
	}
	return convert.Convert(val, v.Type)
}

func variableType(v *variable) string {
	if !v.Typed {
		return "(untyped)"
	}
	return typeString(v.Type)
}

// collectProblems turns attr problems (or, when there are none, the overall
// conversion error) into report problems.
func (a *analysis) collectProblems(w *walker, module, name string, convErr error) {
	for _, attr := range w.attrs {
		if attr.Problem == "" {
			continue
		}
		a.problem(Problem{Kind: ProblemType, Module: module, Variable: name, Path: attr.Path,
			ConsulKey: attr.Source.ConsulKey, Message: attr.Problem})
	}
	if convErr != nil && w.errors == 0 {
		a.problem(Problem{Kind: ProblemType, Module: module, Variable: name, Message: convErr.Error()})
	}
}

func (a *analysis) problem(p Problem) { a.report.Problems = append(a.report.Problems, p) }

// collectUnused records set root values that have no effect.
func (a *analysis) collectUnused(name string, w *walker) {
	for _, attr := range w.attrs {
		if attr.Source.Kind == KindDefault || attr.Source.Kind == KindNone {
			continue
		}
		u := Unused{Variable: name, Path: attr.Path, Source: attr.Source, ConsulKey: attr.Source.ConsulKey}
		switch {
		case attr.Status == StatusDropped:
			u.Reason, u.Detail = UsageDropped, "by the type of var."+name
		case attr.Usage == UsageDropped:
			u.Reason, u.Detail = UsageDropped, attr.UsageDetail
		case attr.Usage == UsageUnused:
			u.Reason = UsageUnused
		default:
			continue
		}
		a.report.Unused = append(a.report.Unused, u)
	}
}

// undeclared records tfvars entries that are not root variables.
func (a *analysis) undeclared() {
	for _, s := range a.sources.Sources {
		for _, name := range sortedKeys(s.Values) {
			if name == consulPathKey || a.root.Variables[name] != nil {
				continue
			}
			w := newWalker(func(path []string) Source { return a.fileSource(s, name, path) }, nil)
			w.dropped(nil, s.Values[name], nil)
			for _, attr := range w.attrs {
				a.report.Unused = append(a.report.Unused, Unused{Reason: "undeclared", Variable: name, Path: attr.Path,
					Source: attr.Source, ConsulKey: attr.Source.ConsulKey, Detail: "no variable \"" + name + "\" declared"})
			}
		}
	}
}

// modules explains the module calls of cfg, recursively.
// Problems inside modules with zero instances (count = 0, empty for_each) are
// not reported: Terraform never evaluates their variables.
func (a *analysis) modules(cfg *config, prefix string, scope *moduleScope, disabled bool) {
	for _, call := range cfg.Calls {
		addr := prefix + "module." + call.Name
		m := Module{Address: addr, Source: call.Source, Remote: !call.Local, Args: []ModuleArg{}, Disabled: disabled}
		if call.CountExpr != nil {
			var zero bool
			m.Count, zero = countText(call, scope)
			m.Disabled = m.Disabled || zero
		}
		problemsBefore := len(a.report.Problems)
		if call.Config == nil {
			a.report.Modules = append(a.report.Modules, m)
			continue
		}
		m.Dir = call.Config.Dir
		child := newScope()
		passed := map[string]bool{}
		for _, arg := range call.Args {
			passed[arg.Name] = true
			ma := ModuleArg{Name: arg.Name, Attrs: []Attr{}}
			cv := call.Config.Variables[arg.Name]
			if cv == nil {
				a.report.Warnings = append(a.report.Warnings, fmt.Sprintf("%s: argument %q is not a variable of %s", addr, arg.Name, call.Source))
				m.Args = append(m.Args, ma)
				continue
			}
			ma.Type = variableType(cv)
			if arg.Var == "" {
				m.Args = append(m.Args, ma)
				continue
			}
			ma.FedBy = strings.Join(append([]string{"var", arg.Var}, arg.Path...), ".")
			ma.Traced = true
			val, ok := scope.values[arg.Var]
			if ok {
				val, ok = getPath(val, arg.Path)
			}
			if !ok {
				// Absent in the caller's (converted) value: the module gets null.
				val = cty.NullVal(cty.DynamicPseudoType)
			}
			origins, parentMasked := scope.origins[arg.Var], scope.masked[arg.Var]
			full := func(path []string) []string { return append(slices.Clone(arg.Path), path...) }
			masked := func(path []string) bool {
				return cv.Sensitive || (parentMasked != nil && parentMasked(full(path)))
			}
			w := newWalker(func(path []string) Source {
				s, _ := lookupOrigin(origins, full(path))
				return s
			}, masked)
			if val.IsNull() && cv.hasDefault && !cv.Nullable {
				val = cv.Default
				w.walk(nil, val, cv.Type, cv.Defaults, &Source{Kind: KindDefault, Name: "variable default"}, false)
			} else {
				w.walk(nil, val, cv.Type, cv.Defaults, nil, false)
			}
			converted, err := convertValue(val, cv)
			a.collectProblems(w, addr, arg.Name, err)
			setUsage(w, call.Config, arg.Name)
			ma.Attrs = w.attrs
			m.Args = append(m.Args, ma)
			if err == nil {
				child.values[arg.Name] = converted
				child.origins[arg.Name] = w.origins
				child.masked[arg.Name] = masked
			}
		}
		for _, name := range sortedKeys(call.Config.Variables) {
			if v := call.Config.Variables[name]; !passed[name] && !v.hasDefault && name != consulPathKey {
				a.problem(Problem{Kind: ProblemMissingArgument, Module: addr, Variable: name, Message: "required module argument is not set"})
			}
		}
		if m.Disabled {
			a.report.Problems = a.report.Problems[:problemsBefore]
			for i := range m.Args {
				for j := range m.Args[i].Attrs {
					m.Args[i].Attrs[j].Problem = ""
				}
			}
		}
		a.report.Modules = append(a.report.Modules, m)
		a.modules(call.Config, addr+".", child, m.Disabled)
	}
}

// countText renders the count/for_each expression and, when it only depends
// on known variables, its value. It also reports whether there are zero
// instances.
func countText(call *moduleCall, scope *moduleScope) (string, bool) {
	text := call.CountKind + " = " + call.CountSrc
	vars := map[string]cty.Value{}
	for k, v := range scope.values {
		vars[k] = v
	}
	ctx := &hcl.EvalContext{Variables: map[string]cty.Value{"var": cty.ObjectVal(vars)}}
	val, diags := call.CountExpr.Value(ctx)
	if diags.HasErrors() || !val.IsWhollyKnown() || val.IsNull() {
		return text, false
	}
	switch {
	case call.CountKind == "count" && val.Type() == cty.Number:
		n := val.AsBigFloat().Text('f', -1)
		if n == "0" {
			return text + " (= 0: module disabled)", true
		}
		return text + " (= " + n + ")", false
	case call.CountKind == "for_each" && val.CanIterateElements():
		if val.LengthInt() == 0 {
			return text + " (empty: module disabled)", true
		}
		return fmt.Sprintf("%s (%d instances)", text, val.LengthInt()), false
	}
	return text, false
}

// Usage ranks, from weakest to strongest evidence of use.
const (
	rankNone = iota
	rankDropped
	rankUnused
	rankUnknown
	rankUsed
)

var rankNames = map[int]string{rankDropped: UsageDropped, rankUnused: UsageUnused, rankUnknown: UsageUnknown, rankUsed: UsageUsed}

// usage tells whether the attribute at path of variable name in cfg is used,
// following pure var traversals into local child modules.
func usage(cfg *config, name string, path []string, depth int) (string, string) {
	rank, detail := usageRank(cfg, name, path, depth)
	return rankNames[rank], detail
}

func usageRank(cfg *config, name string, path []string, depth int) (int, string) {
	best, detail := rankNone, ""
	raise := func(rank int, d string) {
		if rank > best {
			best, detail = rank, d
		}
	}
	for _, ref := range cfg.Refs[name] {
		switch {
		case len(ref) == 0 && len(path) > 0:
			// The whole structured value is used somewhere we cannot follow.
			raise(rankUnknown, "var."+name+" is used as a whole")
		case hasPrefix(path, ref) || hasPrefix(ref, path):
			return rankUsed, ""
		}
	}
	for _, call := range cfg.Calls {
		addr := "module." + call.Name
		for _, arg := range call.Args {
			if arg.Var != name {
				continue
			}
			if !hasPrefix(path, arg.Path) {
				if hasPrefix(arg.Path, path) {
					raise(rankUnknown, "partly passed to "+addr)
				}
				continue
			}
			rest := path[len(arg.Path):]
			var cv *variable
			if call.Config != nil {
				cv = call.Config.Variables[arg.Name]
			}
			if cv == nil || depth >= maxModuleDepth {
				raise(rankUnknown, "passed to "+addr+" (not analysed)")
				continue
			}
			if typeDrops(cv.Type, rest) {
				raise(rankDropped, "by the type of "+addr+"."+arg.Name)
				continue
			}
			rank, d := usageRank(call.Config, arg.Name, rest, depth+1)
			if d == "" {
				d = addr
			} else {
				d = addr + ": " + d
			}
			raise(rank, d)
		}
	}
	if best == rankNone {
		return rankUnused, ""
	}
	return best, detail
}

func hasPrefix(path, prefix []string) bool {
	return len(prefix) <= len(path) && slices.Equal(path[:len(prefix)], prefix)
}

func (a *analysis) summarize() {
	s := &a.report.Summary
	for _, v := range a.report.Variables {
		for _, attr := range v.Attrs {
			if attr.Status != StatusSet && attr.Status != StatusDefault && attr.Status != StatusNull {
				continue
			}
			switch attr.Source.Kind {
			case KindConsul:
				s.Consul++
			case KindEnv:
				s.Env++
			case KindFile:
				s.File++
			case KindDefault:
				s.Default++
			}
		}
	}
	for _, u := range a.report.Unused {
		switch u.Reason {
		case UsageDropped:
			s.Dropped++
		case UsageUnused:
			s.Unused++
		case "undeclared":
			s.Undeclared++
		}
	}
	s.Problems = len(a.report.Problems)
}
