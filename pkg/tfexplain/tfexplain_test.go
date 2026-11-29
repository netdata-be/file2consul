package tfexplain

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var basicEnv = []string{
	"TF_VAR_consul_base_path=env/base",
	"TF_VAR_region=from-env",
	`TF_VAR_tags={a="b"}`,
	"HOME=/nowhere",
}

func analyzeBasic(t *testing.T) *Report {
	t.Helper()
	r, err := Analyze("testdata/basic", Options{
		VarFiles: []string{"testdata/basic/override.tfvars"},
		Env:      basicEnv,
	})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	return r
}

func findVar(t *testing.T, r *Report, name string) Variable {
	t.Helper()
	for _, v := range r.Variables {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("variable %q not in report", name)
	return Variable{}
}

func findAttr(t *testing.T, attrs []Attr, path string) Attr {
	t.Helper()
	for _, a := range attrs {
		if a.Path == path {
			return a
		}
	}
	t.Fatalf("attribute %q not found in %+v", path, attrs)
	return Attr{}
}

func findArg(t *testing.T, r *Report, module, arg string) ModuleArg {
	t.Helper()
	for _, m := range r.Modules {
		if m.Address != module {
			continue
		}
		for _, a := range m.Args {
			if a.Name == arg {
				return a
			}
		}
	}
	t.Fatalf("argument %s.%s not found", module, arg)
	return ModuleArg{}
}

func TestRootVariables(t *testing.T) {
	r := analyzeBasic(t)
	tests := []struct {
		name, variable, path string
		status               string
		source               Source
		value                string
		usage                string
	}{
		{"var-file beats tfvars and env", "region", "", StatusSet, Source{Kind: KindFile, Name: "override.tfvars"}, `"from-var-file"`, UsageUsed},
		{"consul beats env", "consul_base_path", "", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/consul_base_path"}, `"customers/demo"`, UsageUnused},
		{"inline consul key", "nomad", "datacenter", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/nomad/datacenter"}, `["dc1"]`, UsageUsed},
		{"optional default in a consul object", "vault", "address", StatusDefault, Source{Kind: KindDefault, Name: "optional() default"}, `"vault.example.org"`, UsageUnused},
		{"optional default", "nomad", "port", StatusDefault, Source{Kind: KindDefault, Name: "optional() default"}, "4646", UsageUnused},
		{"dropped by root type", "nomad", "extra", StatusDropped, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/nomad/extra"}, `"not-in-type"`, UsageDropped},
		{"env map parsed as HCL", "tags", "a", StatusSet, Source{Kind: KindEnv, Name: "TF_VAR_tags"}, `"b"`, UsageUnknown},
		{"sensitive variable masked", "secret", "", StatusSet, Source{Kind: KindFile, Name: "terraform.tfvars"}, "(sensitive)", UsageUnused},
		{"vault.token masked", "vault", "token", StatusSet, Source{Kind: KindFile, Name: "consul.auto.tfvars.json"}, "(sensitive)", UsageUnused},
		{"used in module via var.X.a", "app", "service.hostname", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/app/service/hostname"}, `"app.example.org"`, UsageUsed},
		{"in module type but unreferenced", "app", "service.port", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/app/service/port"}, `"8080"`, UsageUnused},
		{"dropped by module type", "app", "legacy", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/app/legacy"}, `"old"`, UsageDropped},
		{"referenced in count", "app", "job_enabled", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/app/job_enabled"}, "true", UsageUsed},
		{"primitive used whole", "env", "", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/env"}, `"uat"`, UsageUsed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := findAttr(t, findVar(t, r, tt.variable).Attrs, tt.path)
			if a.Status != tt.status || a.Source != tt.source || a.Value != tt.value || a.Usage != tt.usage {
				t.Errorf("got status=%s source=%+v value=%s usage=%s (%s); want status=%s source=%+v value=%s usage=%s",
					a.Status, a.Source, a.Value, a.Usage, a.UsageDetail, tt.status, tt.source, tt.value, tt.usage)
			}
		})
	}
}

func TestShadowing(t *testing.T) {
	r := analyzeBasic(t)
	tests := []struct {
		variable string
		winner   Source
		shadowed []Source
	}{
		{"region", Source{Kind: KindFile, Name: "override.tfvars"},
			[]Source{{Kind: KindEnv, Name: "TF_VAR_region"}, {Kind: KindFile, Name: "terraform.tfvars"}}},
		{"consul_base_path", Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/consul_base_path"},
			[]Source{{Kind: KindEnv, Name: "TF_VAR_consul_base_path"}}},
		{"tags", Source{Kind: KindEnv, Name: "TF_VAR_tags"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.variable, func(t *testing.T) {
			v := findVar(t, r, tt.variable)
			if v.Source != tt.winner || !slices.Equal(v.Shadowed, tt.shadowed) {
				t.Errorf("got source %+v shadowed %+v; want %+v shadowed %+v", v.Source, v.Shadowed, tt.winner, tt.shadowed)
			}
		})
	}
}

func TestProblems(t *testing.T) {
	r := analyzeBasic(t)
	want := []Problem{
		{Kind: ProblemType, Variable: "limits", Path: "cpu", ConsulKey: "customers/demo/uat/limits/cpu",
			Message: "cannot convert to number: a number is required"},
		{Kind: ProblemMissing, Variable: "required_missing", Message: "required variable is not set"},
	}
	if !slices.Equal(r.Problems, want) {
		t.Errorf("problems:\n got %+v\nwant %+v", r.Problems, want)
	}
	if !r.HasProblems() || r.Summary.Problems != 2 {
		t.Errorf("summary problems = %d", r.Summary.Problems)
	}
	if v := findVar(t, r, "required_missing"); v.Status != StatusMissing {
		t.Errorf("required_missing status = %s", v.Status)
	}
}

func TestUnused(t *testing.T) {
	r := analyzeBasic(t)
	tests := []struct {
		reason, variable, path, consulKey string
	}{
		{"undeclared", "orphan", "x", "customers/demo/uat/orphan/x"},
		{UsageDropped, "nomad", "extra", "customers/demo/uat/nomad/extra"},
		{UsageDropped, "app", "legacy", "customers/demo/uat/app/legacy"},
		{UsageUnused, "app", "service.port", "customers/demo/uat/app/service/port"},
	}
	for _, tt := range tests {
		t.Run(tt.variable+"."+tt.path, func(t *testing.T) {
			for _, u := range r.Unused {
				if u.Variable == tt.variable && u.Path == tt.path {
					if u.Reason != tt.reason || u.ConsulKey != tt.consulKey {
						t.Errorf("got %+v", u)
					}
					return
				}
			}
			t.Errorf("not reported as unused: %+v", r.Unused)
		})
	}
	for _, u := range r.Unused {
		if strings.Contains(u.Path, consulPathKey) || u.Variable == consulPathKey {
			t.Errorf("_consul_path reported: %+v", u)
		}
	}
	if r.Summary.Undeclared != 1 || r.Summary.Dropped != 2 {
		t.Errorf("summary = %+v", r.Summary)
	}
}

func TestModules(t *testing.T) {
	r := analyzeBasic(t)

	svc := findArg(t, r, "module.app", "service")
	if svc.FedBy != "var.app.service" || !svc.Traced {
		t.Errorf("service fed by %q", svc.FedBy)
	}
	settings := findArg(t, r, "module.app", "settings")
	tests := []struct {
		arg     ModuleArg
		path    string
		status  string
		source  Source
		value   string
		problem bool
	}{
		{svc, "hostname", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/app/service/hostname"}, `"app.example.org"`, false},
		{settings, "job_enabled", StatusSet, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/app/job_enabled"}, "true", false},
		{settings, "replicas", StatusDefault, Source{Kind: KindDefault, Name: "optional() default"}, "1", false},
		{settings, "alerting.threshold", StatusDefault, Source{Kind: KindDefault, Name: "optional() default"}, "100", false},
		{settings, "image", StatusNull, Source{Kind: KindDefault, Name: "optional(), no default"}, "null", false},
		{settings, "legacy", StatusDropped, Source{Kind: KindConsul, Name: "consul.auto.tfvars.json", ConsulKey: "customers/demo/uat/app/legacy"}, `"old"`, false},
	}
	for _, tt := range tests {
		t.Run(tt.arg.Name+"."+tt.path, func(t *testing.T) {
			a := findAttr(t, tt.arg.Attrs, tt.path)
			if a.Status != tt.status || a.Source != tt.source || a.Value != tt.value || (a.Problem != "") != tt.problem {
				t.Errorf("got %+v", a)
			}
		})
	}
	if dc := findArg(t, r, "module.app", "dc"); dc.Traced {
		t.Errorf("dc = local.dc should not be traced")
	}
	for _, m := range r.Modules {
		switch m.Address {
		case "module.app":
			if !strings.Contains(m.Count, "(= 1)") {
				t.Errorf("count = %q", m.Count)
			}
		case "module.remote":
			if !m.Remote {
				t.Errorf("module.remote not marked remote")
			}
		}
	}
}

func TestSecretsNeverRendered(t *testing.T) {
	r := analyzeBasic(t)
	for _, f := range []*Report{r, r.Filter("", true), r.Filter("app", false)} {
		var buf bytes.Buffer
		for _, write := range []func(*bytes.Buffer) error{
			func(b *bytes.Buffer) error { return f.WriteText(b) },
			func(b *bytes.Buffer) error { return f.WriteJSON(b) },
			func(b *bytes.Buffer) error { return f.WriteMarkdown(b) },
		} {
			if err := write(&buf); err != nil {
				t.Fatal(err)
			}
		}
		for _, secret := range []string{"hunter2", "s.top-secret-token"} {
			if strings.Contains(buf.String(), secret) {
				t.Errorf("output contains secret %q", secret)
			}
		}
	}
}

func TestFilter(t *testing.T) {
	r := analyzeBasic(t)
	f := r.Filter("app", false)
	if len(f.Modules) != 1 || f.Modules[0].Address != "module.app" {
		t.Errorf("modules = %+v", f.Modules)
	}
	if len(f.Variables) != 1 || f.Variables[0].Name != "app" || f.HasProblems() {
		t.Errorf("variables = %+v problems = %+v", f.Variables, f.Problems)
	}
	p := r.Filter("", true)
	for _, v := range p.Variables {
		if v.Name == "region" || v.Name == "env" {
			t.Errorf("--only problems kept %s", v.Name)
		}
	}
	if len(p.Problems) != 2 {
		t.Errorf("problems = %+v", p.Problems)
	}
}

func TestTofuOverride(t *testing.T) {
	r, err := Analyze("testdata/tofu", Options{})
	if err != nil {
		t.Fatal(err)
	}
	v := findVar(t, r, "flavour")
	if v.Type != "string" || v.Status != StatusDefault || v.Attrs[0].Value != `"tofu"` || v.Attrs[0].Usage != UsageUsed {
		t.Errorf("got %+v", v)
	}
}

func TestFlatConsulPathFile(t *testing.T) {
	dir := "testdata/flat"
	r, err := Analyze(dir, Options{
		VarFiles:       []string{filepath.Join(dir, "values/generated.tfvars.json")},
		ConsulPathFile: filepath.Join(dir, "values/consul_paths.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		variable, path string
		source         Source
	}{
		{"domain", "", Source{Kind: KindConsul, Name: "generated.tfvars.json", ConsulKey: "customers/demo/prd/domain"}},
		{"svc", "host", Source{Kind: KindConsul, Name: "generated.tfvars.json", ConsulKey: "customers/demo/prd/svc/host"}},
		{"svc", "port", Source{Kind: KindDefault, Name: "optional() default"}},
	}
	for _, tt := range tests {
		t.Run(tt.variable+"."+tt.path, func(t *testing.T) {
			if a := findAttr(t, findVar(t, r, tt.variable).Attrs, tt.path); a.Source != tt.source {
				t.Errorf("got %+v want %+v", a.Source, tt.source)
			}
		})
	}
	if r.HasProblems() {
		t.Errorf("problems: %+v", r.Problems)
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := Analyze("testdata/does-not-exist", Options{}); err == nil {
		t.Error("expected an error for a missing directory")
	}
	if _, err := Analyze("testdata/basic", Options{VarFiles: []string{"testdata/missing.tfvars"}}); err == nil {
		t.Error("expected an error for a missing var-file")
	}
}

func TestDisabledModule(t *testing.T) {
	r := analyzeBasic(t)
	for _, m := range r.Modules {
		if m.Address == "module.off" {
			if !m.Disabled || !strings.Contains(m.Count, "module disabled") {
				t.Errorf("module.off = %+v", m)
			}
			if a := findAttr(t, m.Args[0].Attrs, "job_enabled"); a.Status != StatusMissing || a.Problem != "" {
				t.Errorf("job_enabled = %+v", a)
			}
		}
	}
	for _, p := range r.Problems {
		if p.Module == "module.off" {
			t.Errorf("problem reported for disabled module: %+v", p)
		}
	}
}
