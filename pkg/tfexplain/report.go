// Package tfexplain statically explains where the input variables of a
// Terraform/OpenTofu root module get their values from (Consul key, TF_VAR_
// environment variable, tfvars file or default), how those values flow into
// local child modules, which values are unused and which ones would fail type
// conversion. It needs no terraform/tofu binary and no "init".
package tfexplain

// Options controls an analysis.
type Options struct {
	// VarFiles are extra -var-file files, applied in order after the
	// automatically loaded tfvars files.
	VarFiles []string
	// ConsulPathFile is an optional flat JSON file mapping output paths
	// ("a/b/c") to Consul keys, used instead of (or on top of) inline
	// _consul_path maps.
	ConsulPathFile string
	// Env is the process environment as "KEY=value" pairs; only TF_VAR_*
	// entries are used. Nil means no environment variables.
	Env []string
}

// Source kinds.
const (
	KindConsul  = "consul"  // a value from the Consul tfvars file with a known Consul key
	KindFile    = "file"    // a value from a tfvars file
	KindEnv     = "env"     // a TF_VAR_ environment variable
	KindDefault = "default" // a variable default or an optional() attribute default
	KindNone    = "none"    // no value at all
)

// Attribute statuses.
const (
	StatusSet     = "set"     // the value comes from a source (consul, env or file)
	StatusDefault = "default" // the value is a default
	StatusNull    = "null"    // optional attribute without default, or an explicit null
	StatusDropped = "dropped" // present in the value but not in the object type
	StatusMissing = "missing" // required but absent
)

// Usage verdicts for root variable attributes.
const (
	UsageUsed    = "used"    // referenced by an expression
	UsageUnknown = "unknown" // passed on in a way that cannot be followed
	UsageUnused  = "unused"  // never referenced nor passed on
	UsageDropped = "dropped" // only passed to modules whose type drops it
)

// Problem kinds.
const (
	ProblemType            = "type-error"
	ProblemMissing         = "missing-required"
	ProblemMissingArgument = "missing-argument"
)

// Source tells where a value comes from.
type Source struct {
	Kind      string `json:"kind"`
	Name      string `json:"name,omitempty"`       // file name, TF_VAR_ name or kind of default
	ConsulKey string `json:"consul_key,omitempty"` // for KindConsul (and dropped/undeclared consul values)
}

// Attr explains one attribute (leaf) of a variable value. Path is relative to
// the variable; an empty path is the variable itself.
type Attr struct {
	Path        string `json:"path"`
	Status      string `json:"status"`
	Source      Source `json:"source"`
	Value       string `json:"value,omitempty"`
	Passthrough bool   `json:"passthrough,omitempty"` // under map/any: use cannot be determined
	Usage       string `json:"usage,omitempty"`
	UsageDetail string `json:"usage_detail,omitempty"`
	Problem     string `json:"problem,omitempty"`
}

// Problem is something that makes "terraform plan" fail.
type Problem struct {
	Kind      string `json:"kind"`
	Module    string `json:"module,omitempty"` // "" for the root module, else "module.a.module.b"
	Variable  string `json:"variable"`
	Path      string `json:"path,omitempty"`
	ConsulKey string `json:"consul_key,omitempty"`
	Message   string `json:"message"`
}

// Variable explains one root module variable.
type Variable struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Sensitive bool     `json:"sensitive,omitempty"`
	Status    string   `json:"status"` // set, default or missing
	Source    Source   `json:"source"`
	Shadowed  []Source `json:"shadowed,omitempty"` // lower precedence sources that also set it
	Attrs     []Attr   `json:"attrs"`
}

// Module explains one call of a local child module.
type Module struct {
	Address string `json:"address"` // e.g. module.gateway-x or module.a.module.b
	Source  string `json:"source"`
	Dir     string `json:"dir,omitempty"`
	Count   string `json:"count,omitempty"` // count/for_each expression and its value when known
	Remote  bool   `json:"remote,omitempty"`
	// Disabled is set when the module has zero instances; its problems are
	// not reported because Terraform does not evaluate its variables.
	Disabled bool        `json:"disabled,omitempty"`
	Args     []ModuleArg `json:"args"`
}

// ModuleArg explains one argument of a module call.
type ModuleArg struct {
	Name   string `json:"name"`
	FedBy  string `json:"fed_by,omitempty"` // var.X.a.b when the argument is a pure variable traversal
	Traced bool   `json:"traced"`
	Type   string `json:"type,omitempty"` // type of the module variable
	Attrs  []Attr `json:"attrs,omitempty"`
}

// Unused is a value that is set but has no effect.
type Unused struct {
	Reason    string `json:"reason"` // undeclared, dropped or unused
	Variable  string `json:"variable"`
	Path      string `json:"path,omitempty"`
	Source    Source `json:"source"`
	Detail    string `json:"detail,omitempty"`
	ConsulKey string `json:"consul_key,omitempty"`
}

// SourceFile is a value source considered, lowest precedence first.
type SourceFile struct {
	Kind string `json:"kind"` // env, file or consul
	Name string `json:"name"`
}

// Summary counts root variable leaf values per origin.
type Summary struct {
	Consul     int `json:"consul"`
	Env        int `json:"env"`
	File       int `json:"file"`
	Default    int `json:"default"`
	Dropped    int `json:"dropped"`
	Undeclared int `json:"undeclared"`
	Unused     int `json:"unused"`
	Problems   int `json:"problems"`
}

// Report is the result of Analyze.
type Report struct {
	Dir       string       `json:"dir"`
	Sources   []SourceFile `json:"sources"`
	Variables []Variable   `json:"variables"`
	Modules   []Module     `json:"modules"`
	Unused    []Unused     `json:"unused"`
	Problems  []Problem    `json:"problems"`
	Warnings  []string     `json:"warnings,omitempty"`
	Summary   Summary      `json:"summary"`
}

// HasProblems reports whether terraform would fail on the analysed inputs.
func (r *Report) HasProblems() bool { return len(r.Problems) > 0 }
