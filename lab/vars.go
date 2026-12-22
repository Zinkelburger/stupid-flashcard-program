package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"
)

// Every attempt at a task gets its own values: names, sizes, ports, which
// thing is broken. A task declares them under `vars`, in order:
//
//	vars:
//	  user:  {pool: user}                  a name no other variable of this task or exam has
//	  uid:   {int: [2000, 2900]}           a number; a third element is the step
//	  mode:  [uuid, label]                 one of a list
//	  svc:   {rows: [{name: http, port: 80}, {name: https, port: 443}]}   sets @name@ and @port@
//	  mib:   {calc: "@extents@ * @pe@"}    integer arithmetic
//	  path:  {text: "/srv/@dir@"}          text built from earlier variables
//
// Everywhere in the task @name@ is replaced by the value, and a block can
// depend on one: {{if eq .mode "uuid"}}...{{else}}...{{end}}.

// VarSpec is one declared variable.
type VarSpec struct {
	Name   string
	Pick   []string
	Pool   string
	Int    []int
	Calc   string
	Text   string
	Rows   []map[string]string
	Unique string // values with the same Unique never repeat within a task or an exam
}

// VarList keeps the order of the declarations: later ones may use earlier ones.
type VarList []VarSpec

func (l *VarList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: vars must be a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		v := VarSpec{Name: n.Content[i].Value}
		val := n.Content[i+1]
		switch val.Kind {
		case yaml.SequenceNode:
			if err := val.Decode(&v.Pick); err != nil {
				return err
			}
		case yaml.MappingNode:
			var m struct {
				Pick   []string            `yaml:"pick"`
				Pool   string              `yaml:"pool"`
				Int    []int               `yaml:"int"`
				Calc   string              `yaml:"calc"`
				Text   string              `yaml:"text"`
				Rows   []map[string]string `yaml:"rows"`
				Unique string              `yaml:"unique"`
			}
			if err := val.Decode(&m); err != nil {
				return err
			}
			v.Pick, v.Pool, v.Int, v.Calc, v.Text, v.Rows, v.Unique = m.Pick, m.Pool, m.Int, m.Calc, m.Text, m.Rows, m.Unique
		default:
			return fmt.Errorf("line %d: variable %s needs a list or a mapping", val.Line, v.Name)
		}
		if err := v.validate(); err != nil {
			return fmt.Errorf("line %d: %v", val.Line, err)
		}
		*l = append(*l, v)
	}
	return nil
}

func (v *VarSpec) validate() error {
	kinds := 0
	for _, set := range []bool{len(v.Pick) > 0, v.Pool != "", len(v.Int) > 0, v.Calc != "", v.Text != "", len(v.Rows) > 0} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return fmt.Errorf("variable %s needs exactly one of a list, pool, int, calc, text or rows", v.Name)
	}
	if v.Pool != "" {
		if len(pools[v.Pool]) == 0 {
			return fmt.Errorf("variable %s: unknown pool %q", v.Name, v.Pool)
		}
		if v.Unique == "" {
			v.Unique = "pool:" + v.Pool
		}
	}
	if k := len(v.Int); k > 0 && (k < 2 || k > 3 || v.Int[0] > v.Int[1] || (k == 3 && v.Int[2] <= 0)) {
		return fmt.Errorf("variable %s: int needs [low, high] or [low, high, step]", v.Name)
	}
	if v.Unique != "" && len(v.Rows) > 0 {
		return fmt.Errorf("variable %s: unique does not work with rows", v.Name)
	}
	for _, r := range v.Rows {
		if len(r) != len(v.Rows[0]) {
			return fmt.Errorf("variable %s: every row needs the same keys", v.Name)
		}
		for k := range v.Rows[0] {
			if _, ok := r[k]; !ok {
				return fmt.Errorf("variable %s: a row has no %q", v.Name, k)
			}
		}
	}
	return nil
}

// names lists the variables a declaration sets.
func (v *VarSpec) names() []string {
	if len(v.Rows) == 0 {
		return []string{v.Name}
	}
	var out []string
	for k := range v.Rows[0] {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// taken remembers the values used so far, by Unique group.
type taken map[string]bool

// draw picks values for every variable. The same rng state gives the same
// values. used is shared by the tasks of an exam, so that two of them never
// ask for the same user or volume group.
func (l VarList) draw(rng *rand.Rand, used taken) (map[string]string, error) {
	vars := map[string]string{}
	for _, v := range l {
		choose := func() (string, error) {
			switch {
			case v.Pool != "":
				return pools[v.Pool][rng.IntN(len(pools[v.Pool]))], nil
			case len(v.Pick) > 0:
				return v.Pick[rng.IntN(len(v.Pick))], nil
			case len(v.Int) > 0:
				step := 1
				if len(v.Int) == 3 {
					step = v.Int[2]
				}
				return strconv.Itoa(v.Int[0] + step*rng.IntN((v.Int[1]-v.Int[0])/step+1)), nil
			case v.Text != "":
				return render(v.Text, vars)
			case v.Calc != "":
				expr, err := render(v.Calc, vars)
				if err != nil {
					return "", err
				}
				return calc(expr)
			}
			return "", fmt.Errorf("nothing to choose from")
		}
		if len(v.Rows) > 0 {
			for k, raw := range v.Rows[rng.IntN(len(v.Rows))] {
				val, err := render(raw, vars)
				if err != nil {
					return nil, fmt.Errorf("variable %s: %v", v.Name, err)
				}
				vars[k] = val
			}
			continue
		}
		val, err := choose()
		if v.Unique != "" {
			for try := 0; err == nil && used[v.Unique+"="+val]; try++ {
				if try > 500 {
					return nil, fmt.Errorf("variable %s: no unused value left", v.Name)
				}
				val, err = choose()
			}
			used[v.Unique+"="+val] = true
		}
		if err != nil {
			return nil, fmt.Errorf("variable %s: %v", v.Name, err)
		}
		vars[v.Name] = val
	}
	return vars, nil
}

func calc(expr string) (string, error) {
	tv, err := types.Eval(token.NewFileSet(), nil, token.NoPos, expr)
	if err != nil {
		return "", fmt.Errorf("%q: %v", expr, err)
	}
	if tv.Value == nil || tv.Value.Kind() != constant.Int {
		return "", fmt.Errorf("%q is not an integer", expr)
	}
	return tv.Value.ExactString(), nil
}

var placeholder = regexp.MustCompile(`@[A-Za-z][A-Za-z0-9_]*@`)

// render fills in a text of the task. Unknown names are errors.
func render(s string, vars map[string]string) (string, error) {
	if strings.Contains(s, "{{") {
		tmpl, err := template.New("").Option("missingkey=error").Parse(s)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		if err := tmpl.Execute(&b, vars); err != nil {
			return "", err
		}
		s = b.String()
	}
	var missing []string
	s = placeholder.ReplaceAllStringFunc(s, func(m string) string {
		v, ok := vars[strings.Trim(m, "@")]
		if !ok {
			missing = append(missing, m)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("unknown placeholder %s", strings.Join(missing, ", "))
	}
	return s, nil
}

// with returns the task with one set of values filled in everywhere.
func (t *Task) with(vars map[string]string, nonce string) (*Task, error) {
	all := map[string]string{"NONCE": nonce}
	for k, v := range vars {
		all[k] = v
	}
	var firstErr error
	fill := func(where, s string) string {
		out, err := render(s, all)
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("task %s: %s: %v", t.ID, where, err)
		}
		return out
	}
	scripts := func(where string, m map[string]string) map[string]string {
		out := map[string]string{}
		for n, s := range m {
			if s = fill(where+" on "+n, s); strings.TrimSpace(s) != "" {
				out[fill("node of "+where, n)] = s
			}
		}
		return out
	}
	c := *t
	c.Text = fill("text", t.Text)
	c.Explain = fill("explain", t.Explain)
	c.Setup = scripts("setup", t.Setup)
	c.Solve = scripts("solve", t.Solve)
	c.Uses, c.Checks, c.Hints, c.Also, c.Mistakes = nil, nil, nil, nil, nil
	for _, u := range t.Uses {
		if u = fill("uses", u); u != "" {
			c.Uses = append(c.Uses, u)
		}
	}
	for _, k := range t.Checks {
		if !applies(k.When, all) {
			continue
		}
		k.Node = fill("node of "+k.Name, k.Node)
		k.Name, k.Run, k.Why = fill("check name", k.Name), fill("check "+k.Name, k.Run), fill("why of "+k.Name, k.Why)
		c.Checks = append(c.Checks, k)
	}
	for _, h := range t.Hints {
		if h = strings.TrimSpace(fill("hint", h)); h != "" {
			c.Hints = append(c.Hints, h)
		}
	}
	attempts := func(where string, in []Attempt) (out []Attempt) {
		for _, a := range in {
			if !applies(a.When, all) {
				continue
			}
			a.Name = fill(where, a.Name)
			a.Do = scripts(where+" "+a.Name, a.Do)
			fails := a.Fails
			a.Fails = nil
			for _, f := range fails {
				a.Fails = append(a.Fails, fill(where+" fails", f))
			}
			out = append(out, a)
		}
		return out
	}
	c.Also, c.Mistakes = attempts("also", t.Also), attempts("mistakes", t.Mistakes)
	return &c, firstErr
}

// applies evaluates a `when` condition: "name=a|b", several joined by commas.
func applies(when string, vars map[string]string) bool {
	for _, cond := range strings.Split(when, ",") {
		name, want, ok := strings.Cut(strings.TrimSpace(cond), "=")
		if !ok {
			continue
		}
		negate := strings.HasSuffix(name, "!")
		if contains(strings.Split(want, "|"), vars[strings.TrimSuffix(name, "!")]) == negate {
			return false
		}
	}
	return true
}

func newRand(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 0x5ca1ab1e)) }

// drawFresh picks values for a task, as different as possible from the ones
// it had last time.
func (t *Task) drawFresh(last map[string]string, used taken) (map[string]string, taken, error) {
	var best map[string]string
	var bestUsed taken
	bestDiff := -1
	for try := 0; try < 12; try++ {
		u := taken{}
		for k := range used {
			u[k] = true
		}
		vars, err := t.Vars.draw(newRand(rand.Uint64()), u)
		if err != nil {
			return nil, nil, err
		}
		diff := 0
		for k, v := range vars {
			if last[k] != v {
				diff++
			}
		}
		if diff > bestDiff {
			best, bestUsed, bestDiff = vars, u, diff
		}
	}
	return best, bestUsed, nil
}

// current reports whether saved values still fit the task's declarations:
// after an update of the lab they may not.
func (t *Task) current(vars map[string]string) bool {
	n := 0
	for _, v := range t.Vars {
		for _, name := range v.names() {
			if _, ok := vars[name]; !ok {
				return false
			}
			n++
		}
	}
	return n == len(vars)
}

func fmtVars(vars map[string]string) string {
	var out []string
	for k, v := range vars {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// pools are the names tasks draw from. None may exist on a clean node.
var pools = map[string][]string{
	"user": strings.Fields(`harry natasha sarah bob carol dave wendy frank gina hank olga victor rita dana mallory
		ursula amara bjorn chidi daria elif farid greta hiro ines jonas kavya liam mei nadia oscar priya quinn
		rosa sven tariq uma viktor wanda ximena yusuf zofia alma bruno celine dmitri esme felix`),
	"group": strings.Fields(`sysmgrs finance webadmins printers project analysts auditors backupops builders curators
		dbteam designers editors engineers fieldops graphics helpdesk hrteam infra interns labstaff legal
		logistics marketing netops payroll planners qateam research sales secops support testers trainers warehouse writers`),
	"vg": strings.Fields(`vgdata vgapp vgstore vgwork vgarchive vgmedia vgdb vgweb vgprod vgtest vglogs vgcache vgshare
		vgbuild vgdocs vgmail datavg appvg storevg workvg dbvg webvg`),
	"lv": strings.Fields(`lvdata lvapp lvstore lvwork lvarchive lvmedia lvdb lvweb lvprod lvtest lvlogs lvcache lvshare
		lvbuild lvdocs lvmail datalv applv storelv worklv dblv weblv`),
	"dir": strings.Fields(`reports archive projects ledger drawings invoices manuals recipes samples specs surveys
		tickets uploads videos backups contracts datasets exports2 fonts gallery incoming journals keynotes lectures
		minutes notes orders photos quotes releases schedules templates vault`),
	"word": strings.Fields(`amber basil cedar cobalt coral delta ember falcon fjord garnet harbor indigo jasper juniper
		kestrel lagoon maple meadow nectar onyx orchid pebble quartz raven saffron summit thistle topaz umber
		velvet willow zephyr`),
	"password": strings.Fields(`trootent northstar flectrag bluewagon coldharbor dustyroad earlybird fastriver
		greengate highcastle ironbridge longmeadow mudlark oldforest quickfox redlantern silverfern tallgrass
		warmstone yellowdoor`),
}
