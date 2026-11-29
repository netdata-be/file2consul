package tfexplain

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// Filter returns a copy of r limited to one module (by name or address; ""
// for all) and, with onlyProblems, to problems, dropped, missing and unused
// values.
func (r *Report) Filter(module string, onlyProblems bool) *Report {
	out := *r
	if module != "" {
		addr := module
		if !strings.HasPrefix(addr, "module.") {
			addr = "module." + addr
		}
		match := func(a string) bool {
			return a == addr || strings.HasPrefix(a, addr+".") || strings.HasSuffix(a, "."+addr)
		}
		fed := map[string]bool{}
		out.Modules = nil
		for _, m := range r.Modules {
			if match(m.Address) {
				out.Modules = append(out.Modules, m)
				if !strings.Contains(m.Address, ".module.") {
					for _, arg := range m.Args {
						if arg.FedBy != "" {
							fed[strings.SplitN(strings.TrimPrefix(arg.FedBy, "var."), ".", 2)[0]] = true
						}
					}
				}
			}
		}
		out.Variables = nil
		for _, v := range r.Variables {
			if fed[v.Name] {
				out.Variables = append(out.Variables, v)
			}
		}
		out.Unused = nil
		for _, u := range r.Unused {
			if fed[u.Variable] {
				out.Unused = append(out.Unused, u)
			}
		}
		out.Problems = nil
		for _, p := range r.Problems {
			if match(p.Module) || (p.Module == "" && fed[p.Variable]) {
				out.Problems = append(out.Problems, p)
			}
		}
	}
	if onlyProblems {
		vars := out.Variables
		out.Variables = nil
		for _, v := range vars {
			v.Attrs = problemAttrs(v.Attrs, true)
			if len(v.Attrs) > 0 || v.Status == StatusMissing {
				out.Variables = append(out.Variables, v)
			}
		}
		mods := out.Modules
		out.Modules = nil
		for _, m := range mods {
			if m.Disabled {
				continue
			}
			var args []ModuleArg
			for _, arg := range m.Args {
				arg.Attrs = problemAttrs(arg.Attrs, false)
				if len(arg.Attrs) > 0 {
					args = append(args, arg)
				}
			}
			if len(args) > 0 {
				m.Args = args
				out.Modules = append(out.Modules, m)
			}
		}
	}
	if out.Variables == nil {
		out.Variables = []Variable{}
	}
	if out.Modules == nil {
		out.Modules = []Module{}
	}
	if out.Unused == nil {
		out.Unused = []Unused{}
	}
	if out.Problems == nil {
		out.Problems = []Problem{}
	}
	out.Summary.Problems = len(out.Problems)
	return &out
}

func problemAttrs(attrs []Attr, withUnused bool) []Attr {
	var out []Attr
	for _, a := range attrs {
		set := a.Source.Kind != KindDefault && a.Source.Kind != KindNone
		if a.Problem != "" || a.Status == StatusMissing || a.Status == StatusDropped ||
			(withUnused && set && (a.Usage == UsageUnused || a.Usage == UsageDropped)) {
			out = append(out, a)
		}
	}
	return out
}

// WriteJSON writes the report as indented JSON.
func (r *Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// sourceText renders a source, e.g. "consul customers/x/a" or "env TF_VAR_x".
func sourceText(s Source) string {
	switch s.Kind {
	case KindConsul:
		return "consul " + s.ConsulKey
	case KindEnv, KindFile, KindDefault:
		return s.Kind + " " + s.Name
	case KindNone:
		return "-"
	}
	return s.Kind
}

// attrText renders the value column of an attribute.
func attrText(a Attr) string {
	switch a.Status {
	case StatusMissing:
		return "MISSING"
	case StatusDropped:
		return "dropped " + a.Value
	}
	return a.Value
}

func usageText(a Attr) string {
	u := a.Usage
	if a.UsageDetail != "" {
		u += " (" + a.UsageDetail + ")"
	}
	return u
}

func attrName(a Attr, root string) string {
	if a.Path == "" {
		return root
	}
	return a.Path
}

// WriteText writes a human readable report.
func (r *Report) WriteText(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	p := func(format string, args ...any) { fmt.Fprintf(tw, format, args...) }

	p("Root module: %s\n", r.Dir)
	if len(r.Sources) > 0 {
		p("Value sources (lowest precedence first):\n")
		for _, s := range r.Sources {
			p("  %s\t%s\n", s.Kind, s.Name)
		}
	}
	if len(r.Problems) > 0 {
		p("\nPROBLEMS\n")
		for _, pr := range r.Problems {
			p("  ERROR %s\t%s\n", problemSubject(pr), problemDetail(pr))
		}
	}
	if len(r.Variables) > 0 {
		p("\nVariables\n")
		for _, v := range r.Variables {
			head := fmt.Sprintf("  var.%s\t%s\t%s", v.Name, v.Type, sourceText(v.Source))
			if v.Status == StatusMissing {
				head = fmt.Sprintf("  var.%s\t%s\tERROR required but not set", v.Name, v.Type)
			}
			if len(v.Shadowed) > 0 {
				var sh []string
				for _, s := range v.Shadowed {
					sh = append(sh, sourceText(s))
				}
				head += "\t(overrides " + strings.Join(sh, ", ") + ")"
			}
			p("%s\n", head)
			for _, a := range v.Attrs {
				if a.Path == "" && len(v.Attrs) == 1 {
					p("    = %s\t%s\t%s%s\n", attrText(a), sourceText(a.Source), usageText(a), problemSuffix(a))
					continue
				}
				p("    %s\t%s\t%s\t%s%s\n", attrName(a, "(value)"), attrText(a), sourceText(a.Source), usageText(a), problemSuffix(a))
			}
		}
	}
	if len(r.Modules) > 0 {
		p("\nModules\n")
		for _, m := range r.Modules {
			line := fmt.Sprintf("  %s\t%s", m.Address, m.Source)
			if m.Remote {
				line += "\t(remote, not analysed)"
			}
			if m.Disabled {
				line += "\t(no instances: problems not reported)"
			}
			p("%s\n", line)
			if m.Count != "" {
				p("    %s\n", m.Count)
			}
			for _, arg := range m.Args {
				if !arg.Traced {
					p("    %s\t%s\t(expression, not traced)\n", arg.Name, arg.Type)
					continue
				}
				p("    %s <- %s\t%s\n", arg.Name, arg.FedBy, arg.Type)
				for _, a := range arg.Attrs {
					p("      %s\t%s\t%s\t%s%s\n", attrName(a, "(value)"), attrText(a), sourceText(a.Source), usageText(a), problemSuffix(a))
				}
			}
		}
	}
	if len(r.Unused) > 0 {
		p("\nUnused values\n")
		for _, u := range r.Unused {
			p("  %s\t%s\t%s\t%s\n", u.Reason, joinPath(u.Variable, u.Path), sourceText(u.Source), u.Detail)
		}
	}
	for _, warn := range r.Warnings {
		p("\nwarning: %s", warn)
	}
	if len(r.Warnings) > 0 {
		p("\n")
	}
	s := r.Summary
	p("\nSummary: %d from consul, %d env, %d file, %d default, %d dropped, %d undeclared, %d unused, %d problems\n",
		s.Consul, s.Env, s.File, s.Default, s.Dropped, s.Undeclared, s.Unused, s.Problems)
	return tw.Flush()
}

func joinPath(variable, path string) string {
	if path == "" {
		return variable
	}
	return variable + "." + path
}

func problemSubject(p Problem) string {
	s := "var." + joinPath(p.Variable, p.Path)
	if p.Module != "" {
		s = p.Module + "." + s
	}
	return s
}

func problemDetail(p Problem) string {
	d := p.Message
	if p.ConsulKey != "" {
		d += " (consul " + p.ConsulKey + ")"
	}
	return d
}

func problemSuffix(a Attr) string {
	if a.Problem == "" {
		return ""
	}
	return "\tERROR " + a.Problem
}

// mdEscape makes a value safe inside a Markdown table cell.
func mdEscape(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\n", " ")
	if s == "" {
		return " "
	}
	return s
}

func mdCode(s string) string {
	if s == "" {
		return " "
	}
	return "`" + strings.ReplaceAll(mdEscape(s), "`", "'") + "`"
}

// WriteMarkdown writes the report as Markdown tables (e.g. for a merge
// request comment). Large sections are collapsed.
func (r *Report) WriteMarkdown(w io.Writer) error {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	s := r.Summary

	p("### tf-explain: `%s`\n\n", r.Dir)
	p("**%d problems** · %d from consul · %d env · %d file · %d default · %d dropped · %d undeclared · %d unused\n\n",
		s.Problems, s.Consul, s.Env, s.File, s.Default, s.Dropped, s.Undeclared, s.Unused)

	if len(r.Problems) > 0 {
		p("#### Problems\n\n| Kind | Where | Message | Consul key |\n|---|---|---|---|\n")
		for _, pr := range r.Problems {
			p("| %s | %s | %s | %s |\n", pr.Kind, mdCode(problemSubject(pr)), mdEscape(pr.Message), mdCode(pr.ConsulKey))
		}
		p("\n")
	}
	if len(r.Unused) > 0 {
		p("<details><summary>Unused values (%d)</summary>\n\n| Reason | Value | Source | Detail |\n|---|---|---|---|\n", len(r.Unused))
		for _, u := range r.Unused {
			p("| %s | %s | %s | %s |\n", u.Reason, mdCode(joinPath(u.Variable, u.Path)), mdEscape(sourceText(u.Source)), mdEscape(u.Detail))
		}
		p("\n</details>\n\n")
	}
	if len(r.Variables) > 0 {
		p("<details><summary>Root variables (%d)</summary>\n\n| Variable | Value | Source | Usage |\n|---|---|---|---|\n", len(r.Variables))
		for _, v := range r.Variables {
			if v.Status == StatusMissing {
				p("| %s | **MISSING** | - | |\n", mdCode("var."+v.Name))
				continue
			}
			for _, a := range v.Attrs {
				src := sourceText(a.Source)
				if a.Path == "" && len(v.Shadowed) > 0 {
					var sh []string
					for _, s := range v.Shadowed {
						sh = append(sh, sourceText(s))
					}
					src += " (overrides " + strings.Join(sh, ", ") + ")"
				}
				val := mdCode(attrText(a))
				if a.Problem != "" {
					val += " **" + mdEscape(a.Problem) + "**"
				}
				p("| %s | %s | %s | %s |\n", mdCode("var."+joinPath(v.Name, a.Path)), val, mdEscape(src), mdEscape(usageText(a)))
			}
		}
		p("\n</details>\n\n")
	}
	for _, m := range r.Modules {
		disabled := ""
		if m.Disabled {
			disabled = ", no instances"
		}
		p("<details><summary><code>%s</code> (%s%s)</summary>\n\n", m.Address, mdEscape(m.Source), disabled)
		if m.Remote {
			p("Remote module, not analysed.\n\n</details>\n\n")
			continue
		}
		if m.Count != "" {
			p("%s\n\n", mdCode(m.Count))
		}
		p("| Argument | Attribute | Value | Source | Usage |\n|---|---|---|---|---|\n")
		for _, arg := range m.Args {
			if !arg.Traced {
				p("| %s | | _expression, not traced_ | | |\n", mdCode(arg.Name))
				continue
			}
			for _, a := range arg.Attrs {
				val := mdCode(attrText(a))
				if a.Problem != "" {
					val += " **" + mdEscape(a.Problem) + "**"
				}
				p("| %s | %s | %s | %s | %s |\n", mdCode(arg.Name+" <- "+arg.FedBy), mdCode(a.Path), val, mdEscape(sourceText(a.Source)), mdEscape(usageText(a)))
			}
		}
		p("\n</details>\n\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}
