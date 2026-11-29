package tfexplain

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// maxValueLen truncates displayed values.
const maxValueLen = 80

// walker walks a value together with its declared type and explains every
// leaf attribute.
type walker struct {
	origin  func(path []string) Source // source of a value present at path
	masked  func(path []string) bool   // whether the value at path is secret
	attrs   []Attr
	paths   [][]string        // path of every attr, parallel to attrs
	origins map[string]Source // source of every walked node, keyed by pathKey
	errors  int               // number of attrs with a problem
}

func newWalker(origin func([]string) Source, masked func([]string) bool) *walker {
	return &walker{origin: origin, masked: masked, origins: map[string]Source{}}
}

// pathKey joins path segments unambiguously.
func pathKey(path []string) string { return strings.Join(path, "\x00") }

// lookupOrigin finds the source of path, or of its longest known prefix.
func lookupOrigin(origins map[string]Source, path []string) (Source, bool) {
	for i := len(path); i >= 0; i-- {
		if s, ok := origins[pathKey(path[:i])]; ok {
			return s, true
		}
	}
	return Source{}, false
}

func child(path []string, name string) []string {
	return append(append([]string(nil), path...), name)
}

// hasDefault reports whether defs holds an optional() default for name;
// Terraform also applies it when the attribute is explicitly null.
func hasDefault(defs *typeexpr.Defaults, name string) bool {
	if defs == nil {
		return false
	}
	_, ok := defs.DefaultValues[name]
	return ok
}

func childDefaults(defs *typeexpr.Defaults, key string) *typeexpr.Defaults {
	if defs == nil {
		return nil
	}
	if c, ok := defs.Children[key]; ok {
		return c
	}
	return defs.Children[""]
}

// walk explains val (which must not be cty.NilVal) against ty. def is non-nil
// when the value is a default; pass marks values under map/any types.
func (w *walker) walk(path []string, val cty.Value, ty cty.Type, defs *typeexpr.Defaults, def *Source, pass bool) {
	src := w.sourceOf(path, def)
	w.origins[pathKey(path)] = src
	switch {
	case !isObjectLike(val):
		w.leaf(path, val, ty, defs, src, def != nil, pass)
	case ty.IsObjectType():
		m := val.AsValueMap()
		for _, name := range sortedAttrs(ty) {
			p := child(path, name)
			aty := ty.AttributeType(name)
			cdefs := childDefaults(defs, name)
			if v, ok := m[name]; ok && !(v.IsNull() && hasDefault(defs, name)) {
				w.walk(p, v, aty, cdefs, def, pass)
				continue
			}
			if !ty.AttributeOptional(name) {
				w.add(p, Attr{Status: StatusMissing, Source: Source{Kind: KindNone}, Problem: "attribute is required but missing"})
				w.errors++
				continue
			}
			if defs != nil {
				if dv, ok := defs.DefaultValues[name]; ok {
					w.walk(p, dv, aty, cdefs, &Source{Kind: KindDefault, Name: "optional() default"}, pass)
					continue
				}
			}
			w.origins[pathKey(p)] = Source{Kind: KindDefault, Name: "optional(), no default"}
			w.add(p, Attr{Status: StatusNull, Source: Source{Kind: KindDefault, Name: "optional(), no default"}, Value: "null", Passthrough: pass})
		}
		for _, name := range sortedKeys(m) {
			if name != consulPathKey && !ty.HasAttribute(name) {
				w.dropped(child(path, name), m[name], def)
			}
		}
	case ty.IsMapType():
		m := val.AsValueMap()
		for _, name := range sortedKeys(m) {
			if name != consulPathKey {
				w.walk(child(path, name), m[name], ty.ElementType(), childDefaults(defs, ""), def, true)
			}
		}
	case ty == cty.DynamicPseudoType:
		m := val.AsValueMap()
		for _, name := range sortedKeys(m) {
			if name != consulPathKey {
				w.walk(child(path, name), m[name], cty.DynamicPseudoType, nil, def, true)
			}
		}
	default:
		// An object given where a primitive, list, set or tuple is expected.
		w.leaf(path, val, ty, defs, src, def != nil, pass)
	}
}

func (w *walker) sourceOf(path []string, def *Source) Source {
	if def != nil {
		return *def
	}
	return w.origin(path)
}

func (w *walker) leaf(path []string, val cty.Value, ty cty.Type, defs *typeexpr.Defaults, src Source, isDefault, pass bool) {
	a := Attr{Status: StatusSet, Source: src, Passthrough: pass, Value: w.format(path, val)}
	if isDefault {
		a.Status = StatusDefault
	}
	if val.IsNull() {
		a.Status = StatusNull
	}
	if ty != cty.DynamicPseudoType && !val.IsNull() {
		v := val
		if defs != nil {
			v = defs.Apply(v)
		}
		if _, err := convert.Convert(v, ty); err != nil {
			a.Problem = conversionMessage(err, ty)
			w.errors++
		}
	}
	w.add(path, a)
}

// dropped lists every leaf under val as dropped.
func (w *walker) dropped(path []string, val cty.Value, def *Source) {
	if isObjectLike(val) {
		m := val.AsValueMap()
		for _, name := range sortedKeys(m) {
			if name != consulPathKey {
				w.dropped(child(path, name), m[name], def)
			}
		}
		return
	}
	w.add(path, Attr{Status: StatusDropped, Source: w.sourceOf(path, def), Value: w.format(path, val)})
}

func (w *walker) add(path []string, a Attr) {
	a.Path = strings.Join(path, ".")
	w.attrs = append(w.attrs, a)
	w.paths = append(w.paths, path)
}

func (w *walker) format(path []string, val cty.Value) string {
	if w.masked != nil && w.masked(path) {
		return "(sensitive)"
	}
	return formatValue(val)
}

// formatValue renders a value as compact JSON.
func formatValue(val cty.Value) string {
	switch {
	case val == cty.NilVal:
		return ""
	case !val.IsWhollyKnown():
		return "(unknown)"
	case val.IsNull():
		return "null"
	}
	b, err := ctyjson.Marshal(val, val.Type())
	if err != nil {
		return "(unprintable)"
	}
	s := string(b)
	if utf8.RuneCountInString(s) > maxValueLen {
		s = string([]rune(s)[:maxValueLen-3]) + "..."
	}
	return s
}

// conversionMessage turns a convert error into a readable message.
func conversionMessage(err error, ty cty.Type) string {
	var pe cty.PathError
	if errors.As(err, &pe) && len(pe.Path) > 0 {
		return fmt.Sprintf("%s: %s", formatCtyPath(pe.Path), pe.Error())
	}
	return fmt.Sprintf("cannot convert to %s: %s", typeString(ty), err.Error())
}

// formatCtyPath renders a cty.Path relative to the value, e.g. ".a[0].b".
func formatCtyPath(p cty.Path) string {
	var b strings.Builder
	for _, step := range p {
		switch s := step.(type) {
		case cty.GetAttrStep:
			b.WriteString("." + s.Name)
		case cty.IndexStep:
			if s.Key.Type() == cty.String {
				fmt.Fprintf(&b, "[%q]", s.Key.AsString())
			} else {
				b.WriteString("[" + s.Key.AsBigFloat().Text('f', -1) + "]")
			}
		}
	}
	return strings.TrimPrefix(b.String(), ".")
}

// typeString renders a type constraint like Terraform does.
func typeString(ty cty.Type) string {
	if ty == cty.NilType {
		return ""
	}
	return typeexpr.TypeString(ty)
}

func sortedAttrs(ty cty.Type) []string {
	names := make([]string, 0, len(ty.AttributeTypes()))
	for n := range ty.AttributeTypes() {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// getPath follows attribute names into val. It returns false when an
// attribute is absent.
func getPath(val cty.Value, path []string) (cty.Value, bool) {
	for _, name := range path {
		if !isObjectLike(val) {
			return cty.NilVal, false
		}
		v, ok := val.AsValueMap()[name]
		if !ok {
			return cty.NilVal, false
		}
		val = v
	}
	return val, true
}

// typeDrops reports whether an object type along path lacks the next
// attribute, i.e. Terraform's conversion would silently drop the value.
func typeDrops(ty cty.Type, path []string) bool {
	for _, name := range path {
		switch {
		case ty.IsObjectType():
			if !ty.HasAttribute(name) {
				return true
			}
			ty = ty.AttributeType(name)
		case ty.IsMapType():
			ty = ty.ElementType()
		default:
			return false
		}
	}
	return false
}
