package cliargs

// BadgeTarget is the -badge flag value: the path argument is optional.
// Bare `-badge` (no value token) writes badge-<tool>.svg in the CWD;
// `-badge PATH` names a file or directory. The flag's absence leaves On
// false (badge off) so a config key can still supply a path.
type BadgeTarget struct {
	On   bool
	Path string
}

// String implements flag.Value: "" when off, else the resolved path.
func (t *BadgeTarget) String() string {
	if t == nil || !t.On {
		return ""
	}
	return t.Path
}

// Set implements flag.Value. An empty value also means the CWD — once the
// badge was asked for there is no "on with no target" state.
func (t *BadgeTarget) Set(v string) error {
	if v == "" {
		v = "."
	}
	t.On, t.Path = true, v
	return nil
}

// BareFlagValue admits the bare no-value form via SplitPositional; the bare
// "." resolves through the badge dir-hint rule to badge-<tool>.svg.
func (t *BadgeTarget) BareFlagValue() string { return "." }
