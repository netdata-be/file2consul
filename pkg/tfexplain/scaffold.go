package tfexplain

import (
	"bytes"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	f2cconfig "github.com/netdata-be/file2consul/internal/config"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
	"go.yaml.in/yaml/v3"
)

// ScaffoldOptions configure Scaffold.
type ScaffoldOptions struct {
	// All also writes optional attributes and variables with a default,
	// filled with their defaults. Otherwise only what has to be set.
	All bool
	// Root is the key that holds the variables, e.g. "{PATH}" for a
	// file2consul input file with absolute keys; "" writes the variables at
	// the top level, for file2consul -relative.
	Root string
}

// shape is what a variable (or attribute) looks like: an object with
// attributes, or a leaf of type ty.
type shape struct {
	attrs    map[string]*shape // nil for a leaf
	ty       cty.Type          // leaf type; cty.NilType when unknown
	required bool              // must be set (relative to its parent)
	toggle   bool              // read by a module count/for_each (job_enabled)
	usedIn   string            // where an optional value is read, e.g. templates/nomad-job.tpl
	notes    []string          // validation error messages about this value
	def      cty.Value         // default, cty.NilVal when none
	desc     string
}

func (s *shape) isObject() bool { return s.attrs != nil }

func (s *shape) child(name string) *shape {
	if s.attrs == nil {
		s.attrs = map[string]*shape{}
	}
	c := s.attrs[name]
	if c == nil {
		c = &shape{}
		s.attrs[name] = c
	}
	return c
}

// lookup returns the existing shape at path, or nil.
func (s *shape) lookup(path []string) *shape {
	n := s
	for _, p := range path {
		c, ok := n.attrs[p]
		if !ok {
			return nil
		}
		n = c
	}
	return n
}

// addType adds a type constraint (with its optional() defaults).
func (s *shape) addType(ty cty.Type, defs *typeexpr.Defaults) {
	if ty.IsObjectType() {
		for name, aty := range ty.AttributeTypes() {
			c := s.child(name)
			if !ty.AttributeOptional(name) {
				c.required = true
			}
			if defs != nil {
				if v, ok := defs.DefaultValues[name]; ok && c.def == cty.NilVal {
					c.def = v
				}
			}
			c.addType(aty, childDefaults(defs, name))
		}
		return
	}
	if !s.isObject() && (s.ty == cty.NilType || s.ty == cty.DynamicPseudoType) {
		s.ty = ty
	}
}

// merge adds what src knows to s.
func (s *shape) merge(src *shape) {
	s.required = s.required || src.required
	s.toggle = s.toggle || src.toggle
	if s.usedIn == "" {
		s.usedIn = src.usedIn
	}
	for _, n := range src.notes {
		if !slices.Contains(s.notes, n) {
			s.notes = append(s.notes, n)
		}
	}
	if s.def == cty.NilVal {
		s.def = src.def
	}
	if s.desc == "" {
		s.desc = src.desc
	}
	if src.isObject() {
		for name, c := range src.attrs {
			s.child(name).merge(c)
		}
	} else if !s.isObject() && (s.ty == cty.NilType || s.ty == cty.DynamicPseudoType) {
		s.ty = src.ty
	}
}

// applyDefault sets the default value val on s and its attributes,
// overriding optional() defaults: a variable default is what Terraform
// passes on, the type only fills the attributes it lacks.
func (s *shape) applyDefault(val cty.Value) {
	if val == cty.NilVal || !val.IsKnown() || val.IsNull() {
		return
	}
	ty := val.Type()
	if (ty.IsObjectType() || ty.IsMapType()) && (s.isObject() || s.ty == cty.NilType || s.ty == cty.DynamicPseudoType) && val.LengthInt() > 0 {
		for it := val.ElementIterator(); it.Next(); {
			k, v := it.Element()
			s.child(k.AsString()).applyDefault(v)
		}
		return
	}
	if !s.isObject() {
		s.def = val
		if s.ty == cty.NilType || s.ty == cty.DynamicPseudoType {
			s.ty = ty
		}
	}
}

// at returns the shape at path below s, creating objects on the way.
func (s *shape) at(path []string, required bool) *shape {
	n := s
	for _, p := range path {
		n = n.child(p)
		n.required = n.required || required
	}
	return n
}

// annotate marks what the module that declares variable name does with
// it: values its templates interpolate and its validation rules. root is
// the root module directory; template paths are shown relative to it.
func (s *shape) annotate(cfg *config, name, root string) {
	for _, r := range cfg.TemplateRefs[name] {
		if n := s.lookup(r.Path); n != nil && n.usedIn == "" {
			n.usedIn = r.File
			if rel, err := filepath.Rel(root, r.File); err == nil {
				n.usedIn = filepath.ToSlash(rel)
			}
		}
	}
	for _, v := range cfg.Variables[name].Validations {
		if v.Message == "" {
			continue
		}
		for _, p := range v.Paths {
			if n := s.lookup(p); n != nil && !slices.Contains(n.notes, v.Message) {
				n.notes = append(n.notes, v.Message)
			}
		}
	}
}

// varShape builds the shape of variable name of cfg: its own type, or for
// an untyped variable the types of the module inputs it is passed to
// (settings = var.x, service = var.x.service), followed down nested
// modules.
func varShape(cfg *config, name, root string, depth int) *shape {
	v := cfg.Variables[name]
	s := &shape{ty: cty.NilType, desc: v.Description}
	if v.Typed && v.Type != cty.DynamicPseudoType {
		s.addType(v.Type, v.Defaults)
	} else if depth < maxModuleDepth {
		for _, call := range cfg.Calls {
			if call.Config == nil {
				continue
			}
			for _, arg := range call.Args {
				cv := call.Config.Variables[arg.Name]
				if arg.Var != name || cv == nil {
					continue
				}
				sub := varShape(call.Config, arg.Name, root, depth+1)
				sub.applyDefault(cv.Default)
				required := !cv.hasDefault
				sub.required = sub.required || required
				s.at(arg.Path, required).merge(sub)
			}
		}
	}
	s.annotate(cfg, name, root)
	return s
}

// needed reports whether s is written without All: it must be set, it
// switches a module on or off, or a template reads it while it has no
// default (null makes templatefile fail).
func (s *shape) needed() bool {
	return s.required || s.toggle || (s.usedIn != "" && s.def == cty.NilVal)
}

// hasNeeded reports whether something below s is needed.
func (s *shape) hasNeeded() bool {
	for _, c := range s.attrs {
		if c.needed() || c.hasNeeded() {
			return true
		}
	}
	return false
}

// isVaultRef reports whether s is the object consul_to_json makes of a
// #vaultPath / #vaultSecret directive.
func (s *shape) isVaultRef() bool {
	if len(s.attrs) != 3 {
		return false
	}
	for _, k := range []string{"mount_point", "path", "secret"} {
		if _, ok := s.attrs[k]; !ok {
			return false
		}
	}
	return true
}

// Scaffold writes a file2consul YAML input file for the root module in
// dir: the variables, with the structure of their type (or of the module
// inputs an untyped variable is passed to). By default only what has to
// be set; with All every attribute, filled with its default. Values that
// still have to be filled in are ~ with a comment, so a forgotten one
// stays empty in Consul and Terraform reports it.
func Scaffold(dir string, opt ScaffoldOptions) ([]byte, error) {
	cfg, err := loadConfig(dir, 0)
	if err != nil {
		return nil, err
	}
	// Attributes a module count/for_each reads: the switches of the root.
	toggles := map[string][][]string{}
	for _, call := range cfg.Calls {
		if call.CountExpr == nil {
			continue
		}
		for _, tr := range call.CountExpr.Variables() {
			if name, path, ok := splitVarTraversal(tr); ok && len(path) > 0 {
				toggles[name] = append(toggles[name], path)
			}
		}
	}

	body := &yaml.Node{Kind: yaml.MappingNode}
	var skipped []string
	type entry struct {
		name string
		s    *shape
	}
	var entries []entry
	for _, name := range slices.Sorted(maps.Keys(cfg.Variables)) {
		v := cfg.Variables[name]
		if name == consulPathKey {
			continue // written by consul_to_json
		}
		s := varShape(cfg, name, cfg.Dir, 0)
		if v.Sensitive && !s.isObject() {
			// A secret value does not belong in Consul (use #vaultSecret);
			// an object such as vault {address, token} is written without
			// the token, which consul_to_json adds.
			skipped = append(skipped, name)
			continue
		}
		s.applyDefault(v.Default)
		s.required = !v.hasDefault
		for _, p := range toggles[name] {
			if n := s.lookup(p); n != nil {
				n.toggle = true
			}
		}
		if !opt.All && !s.required && !s.hasNeeded() {
			continue
		}
		entries = append(entries, entry{name, s})
	}
	for _, e := range sortEntries(entries, func(e entry) (string, bool) { return e.name, e.s.isObject() }) {
		writeShape(body, e.name, e.s, []string{e.name}, opt)
	}

	mode := "the values that have to be set"
	if opt.All {
		mode = "all values, with their defaults"
	}
	head := []string{
		fmt.Sprintf("# Generated by consul_to_json tf-scaffold from %s: %s.", dir, mode),
		"# ~ still has to be filled in; the comment gives the Terraform type.",
	}
	if len(skipped) > 0 {
		head = append(head, "# Not included (sensitive): "+strings.Join(skipped, ", "))
	}
	doc := body
	if opt.Root != "" {
		doc = &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: opt.Root}, body}}
	}
	if len(doc.Content) == 0 {
		return []byte("---\n" + strings.Join(head, "\n") + "\n# Nothing has to be set.\n"), nil
	}
	first := doc.Content[0]
	first.HeadComment = strings.TrimSuffix(strings.Join(head, "\n")+"\n"+first.HeadComment, "\n")
	var b bytes.Buffer
	b.WriteString("---\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{doc}}); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return f2cconfig.GroupBlocks(b.Bytes()), nil
}

// sortEntries orders one level: leaves first, then objects, each by name.
func sortEntries[T any](items []T, key func(T) (string, bool)) []T {
	out := slices.Clone(items)
	slices.SortStableFunc(out, func(a, b T) int {
		na, oa := key(a)
		nb, ob := key(b)
		if oa != ob {
			if oa {
				return 1
			}
			return -1
		}
		return strings.Compare(na, nb)
	})
	return out
}

// headComment joins comment lines (without "#") for a key.
func headComment(lines ...string) string {
	var out []string
	for _, l := range lines {
		for _, part := range strings.Split(strings.TrimSpace(l), "\n") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, "# "+part)
			}
		}
	}
	return strings.Join(out, "\n")
}

// writeShape adds name: <value or mapping> to m.
func writeShape(m *yaml.Node, name string, s *shape, path []string, opt ScaffoldOptions) {
	key := &yaml.Node{Kind: yaml.ScalarNode, Value: name}
	var comments []string
	if len(path) == 1 {
		comments = append(comments, s.desc)
	}
	for _, n := range s.notes {
		comments = append(comments, "validation: "+n)
	}
	if s.isVaultRef() {
		comments = append(comments, fmt.Sprintf("or instead of these three lines: %s: '#vaultPath <path>' (or '#vaultSecret <path>')", name))
	}
	key.HeadComment = headComment(comments...)
	if !s.isObject() {
		m.Content = append(m.Content, key, leafNode(s, opt))
		return
	}
	sub := &yaml.Node{Kind: yaml.MappingNode}
	type attr struct {
		name string
		s    *shape
	}
	var attrs []attr
	providedOnly := false // every needed attribute is added by consul_to_json
	for n, c := range s.attrs {
		switch {
		case n == consulPathKey:
			continue // written by consul_to_json
		case len(path) == 1 && path[0] == "vault" && n == "token":
			providedOnly = true
			continue // added by consul_to_json from VAULT_TOKEN
		case !opt.All && !c.needed() && !c.hasNeeded():
			continue
		}
		attrs = append(attrs, attr{n, c})
	}
	if len(attrs) == 0 && providedOnly {
		return
	}
	order := func(a attr) (string, bool) { return a.name, a.s.isObject() }
	if s.isVaultRef() {
		// mount_point, path, secret: in the order consul_to_json writes them.
		order = func(a attr) (string, bool) { return a.name, false }
	}
	for _, a := range sortEntries(attrs, order) {
		writeShape(sub, a.name, a.s, append(slices.Clone(path), a.name), opt)
	}
	if len(sub.Content) == 0 {
		sub.Style = yaml.FlowStyle // {}: present, its attributes get their defaults
	}
	m.Content = append(m.Content, key, sub)
}

func scalar(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: v} }

// leafNode returns the YAML value of a leaf: its default, or ~ with a
// comment when it has to be filled in.
func leafNode(s *shape, opt ScaffoldOptions) *yaml.Node {
	typ := "any"
	if s.ty != cty.NilType && s.ty != cty.DynamicPseudoType {
		typ = typeexpr.TypeString(s.ty)
	}
	if s.def == cty.NilVal || s.def.IsNull() || !s.def.IsKnown() {
		parts := []string{typ}
		switch {
		case !s.required && s.usedIn != "":
			parts = append(parts, "optional, but read by "+s.usedIn)
		case !s.required:
			parts = append(parts, "optional, no default")
		case opt.All:
			parts = append(parts, "required") // without All everything shown is required
		}
		n := scalar("~")
		n.LineComment = "# " + strings.Join(parts, ", ")
		return n
	}
	v := s.def
	switch ty := v.Type(); {
	case ty == cty.String:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: v.AsString(), Tag: "!!str"}
	case ty == cty.Number:
		return scalar(v.AsBigFloat().Text('f', -1))
	case ty == cty.Bool:
		return scalar(fmt.Sprint(v.True()))
	}
	// Lists, maps and objects as inline JSON: file2consul writes them as a
	// JSON value, consul_to_json reads them back with their types.
	data, err := ctyjson.Marshal(v, v.Type())
	if err != nil {
		return scalar("~")
	}
	var n yaml.Node
	if err := yaml.Unmarshal(data, &n); err != nil || len(n.Content) == 0 {
		return scalar("~")
	}
	flow(n.Content[0])
	return n.Content[0]
}

func flow(n *yaml.Node) {
	if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
		n.Style = yaml.FlowStyle
	}
	for _, c := range n.Content {
		flow(c)
	}
}
