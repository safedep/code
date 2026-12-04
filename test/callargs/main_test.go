//go:build callargs

// Package callargs measures how well the call graph reads the arguments of
// crypto call sites in a pinned corpus of open source repositories.
// README.md says how to run it.
package callargs

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	iofs "io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/safedep/code/core"
	"github.com/safedep/code/lang"
	"github.com/safedep/code/parser"
	"github.com/safedep/code/plugin/callgraph"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// corpusEnv names the directory that scripts/fetch_callargs_corpus.sh
	// fills.
	corpusEnv = "CALLARGS_CORPUS"

	// outEnv names a directory. TestSites writes sites.dynamic.json to it,
	// TestMeasure writes measure.txt and detail.tsv, and TestPerf appends
	// to perf.txt.
	outEnv = "CALLARGS_OUT"

	sitesFile = "sites.json"

	// buildTimeout bounds the parse and the build of one file.
	buildTimeout = 30 * time.Second
)

var update = flag.Bool("update", false, "write sites.json from the oracle, and keep its review marks")

// Site is one slot of one call site, with the value that the oracle reads.
type Site struct {
	Lang   string `json:"lang"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Col    int    `json:"col"`
	Callee string `json:"callee"`
	Method string `json:"method"`
	Kind   string `json:"kind"`
	Slot   slot   `json:"slot"`
	// Written is the position of the argument as the source writes it, or
	// -1 for a field of a Go composite literal.
	Written int `json:"written"`
	// Via is how a prop slot reaches its object: literal, or var-<class>
	// for a name that holds it.
	Via string `json:"via,omitempty"`
	// Class is where the value is: direct, local, file, or dynamic for a
	// slot that the oracle leaves out.
	Class string `json:"class"`
	// Shape is literal, call, qualified or type.
	Shape    string `json:"shape"`
	Want     string `json:"want"`
	RecvType string `json:"recv_type,omitempty"`
	// Reviewed names the person who read the label in the source.
	Reviewed string `json:"reviewed,omitempty"`
}

func (s Site) key() string {
	return fmt.Sprintf("%s:%d:%d %s %s %d", s.File, s.Line, s.Col, s.Callee, s.Slot.Kind+"/"+s.Slot.Name, s.Slot.Index)
}

func (s Site) pattern() string {
	p := s.Slot.Kind
	if s.Via != "" {
		p += "(" + s.Via + ")"
	}
	return p + "/" + s.Class + "/" + s.Shape
}

var skippedDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true, "dist": true, "build": true, "third_party": true, "testdata": true, ".github": true}

var families = map[core.LanguageCode]string{
	core.LanguageCodeGo:         "go",
	core.LanguageCodePython:     "python",
	core.LanguageCodeJavascript: "js",
	core.LanguageCodeTypescript: "js",
	core.LanguageCodeJava:       "java",
}

type source struct {
	rel    string
	path   string
	lang   core.Language
	family string
}

func corpusDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv(corpusEnv)
	if dir == "" {
		t.Skipf("%s is not set: run scripts/fetch_callargs_corpus.sh", corpusEnv)
	}
	return dir
}

// sources returns the files of the corpus in path order. The first
// directory of a path names the language of its set, so a JavaScript file
// of a Python repository is no source.
func sources(t *testing.T, corpus string) []source {
	t.Helper()
	var out []source
	err := filepath.WalkDir(corpus, func(path string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skippedDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasSuffix(path, ".min.js") {
			return nil
		}
		l, ok := lang.ResolveLanguageFromPath(path)
		if !ok {
			return nil
		}
		family := families[l.Meta().Code]
		rel, err := filepath.Rel(corpus, path)
		if err != nil {
			return err
		}
		if family == "" || strings.SplitN(rel, string(filepath.Separator), 2)[0] != family {
			return nil
		}
		out = append(out, source{rel: rel, path: path, lang: l, family: family})
		return nil
	})
	require.NoError(t, err)
	slices.SortFunc(out, func(a, b source) int { return strings.Compare(a.rel, b.rel) })
	return out
}

func parse(ctx context.Context, s source) (core.ParseTree, int, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil, 0, err
	}
	tree, err := parser.ParseBytes(ctx, s.lang, data, parser.WithFileName(s.rel))
	return tree, len(data), err
}

func build(s source) (*callgraph.CallGraph, error) {
	ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
	defer cancel()
	tree, _, err := parse(ctx, s)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	return callgraph.Build(ctx, tree)
}

func readSites(t *testing.T) []Site {
	t.Helper()
	data, err := os.ReadFile(sitesFile)
	require.NoError(t, err)
	var sites []Site
	require.NoError(t, json.Unmarshal(data, &sites))
	return sites
}

// TestSites runs the oracle over the corpus and checks that it gives the
// sites of sites.json. With -update it writes sites.json.
func TestSites(t *testing.T) {
	corpus := corpusDir(t)
	var all []Site
	for _, s := range sources(t, corpus) {
		data, err := os.ReadFile(s.path)
		require.NoError(t, err)
		tree, err := parser.ParseBytes(context.Background(), s.lang, data, parser.WithFileName(s.rel))
		if err != nil {
			continue
		}
		root := tree.Tree().RootNode()
		o := &oracle{lang: s.family, syn: syntaxes[s.family], src: data, root: root}
		o.label(root, s.rel, &all)
		tree.Close()
	}
	var labelled, dynamic []Site
	for _, s := range all {
		if s.Class == "dynamic" {
			dynamic = append(dynamic, s)
		} else {
			labelled = append(labelled, s)
		}
	}

	committed := readSites(t)
	reviews := map[string]string{}
	for _, s := range committed {
		if s.Reviewed != "" {
			reviews[s.key()] = s.Reviewed
		}
	}
	for i := range labelled {
		labelled[i].Reviewed = reviews[labelled[i].key()]
	}

	if dir := os.Getenv(outEnv); dir != "" {
		writeJSON(t, filepath.Join(dir, "sites.dynamic.json"), dynamic)
	}
	if *update {
		writeJSON(t, sitesFile, labelled)
		t.Logf("%d labelled sites, %d dynamic slots", len(labelled), len(dynamic))
		return
	}
	assert.Equal(t, committed, labelled, "the oracle no longer gives sites.json: read the difference, then run with -update")
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.MarshalIndent(v, "", " ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

// TestMeasure builds the call graph of each file that has a site, and
// compares the values of each slot with its label.
func TestMeasure(t *testing.T) {
	corpus := corpusDir(t)
	byFile := map[string][]Site{}
	for _, s := range readSites(t) {
		byFile[s.File] = append(byFile[s.File], s)
	}
	tallies := map[string]*tally{}
	add := func(key, o string) {
		if tallies[key] == nil {
			tallies[key] = &tally{}
		}
		tallies[key].add(o)
	}
	var lines []string
	for _, s := range sources(t, corpus) {
		fileSites := byFile[s.rel]
		if len(fileSites) == 0 {
			continue
		}
		cg, err := build(s)
		for _, site := range fileSites {
			o, got := "missing", "build failed"
			if err == nil {
				o, got = evaluate(cg, site)
			}
			add(site.Lang+" "+site.pattern(), o)
			add(site.Lang+" TOTAL", o)
			add("ALL TOTAL", o)
			lines = append(lines, fmt.Sprintf("%s\t%s:%d\t%s\t%s\twant=%s\t%s\t%s", o, site.File, site.Line, site.Callee, site.pattern(), site.Want, site.Slot.Name, got))
		}
	}
	table := tallyTable(tallies)
	t.Log("\n" + table)
	if dir := os.Getenv(outEnv); dir != "" {
		slices.Sort(lines)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "measure.txt"), []byte(table), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "detail.tsv"), []byte(strings.Join(lines, "\n")+"\n"), 0o644))
	}
}

// lastSegment returns the last name of a namespace, as P256 for
// crypto//elliptic//P256.
func lastSegment(ns string) string {
	if i := strings.LastIndex(ns, "//"); i >= 0 {
		return ns[i+2:]
	}
	return ns
}

// properties returns the properties of an object argument. It reads the
// field by reflection, so the harness builds against an API with no
// Properties.
func properties(arg callgraph.CallArgument) ([]callgraph.CallArgument, bool) {
	f := reflect.ValueOf(arg).FieldByName("Properties")
	if !f.IsValid() {
		return nil, false
	}
	props, ok := f.Interface().([]callgraph.CallArgument)
	return props, ok
}

// receiverTypes returns the declared types of the receiver of a call. It
// reads the field by reflection, so the harness builds against an API with
// no ReceiverTypes.
func receiverTypes(ref callgraph.CallReference) []string {
	f := reflect.ValueOf(ref).FieldByName("ReceiverTypes")
	if !f.IsValid() {
		return nil
	}
	types, _ := f.Interface().([]string)
	return types
}

// receiverOutcome compares the declared types of a receiver with the
// wanted simple name. A type with no import keeps its simple name.
func receiverOutcome(types []string, site Site) string {
	switch {
	case len(types) == 0:
		return "missing"
	case !slices.ContainsFunc(types, func(t string) bool { return lastSegment(t) == site.RecvType }):
		return "wrong"
	case len(types) > 1:
		return "noisy"
	}
	return "right"
}

func matches(v callgraph.ArgumentValue, site Site) bool {
	if site.Shape == "literal" {
		return v.Literal && v.Namespace == site.Want
	}
	return !v.Literal && lastSegment(v.Namespace) == site.Want
}

// outcome compares the values of a slot with the wanted value. A value
// that is a name of the file is no resolved value.
func outcome(values []callgraph.ArgumentValue, site Site, file string) string {
	seen := map[callgraph.ArgumentValue]bool{}
	right, other, resolved := 0, 0, 0
	for _, v := range values {
		if seen[v] {
			continue
		}
		seen[v] = true
		if matches(v, site) {
			right++
			continue
		}
		other++
		if v.Literal || !strings.HasPrefix(v.Namespace, file+"//") {
			resolved++
		}
	}
	switch {
	case right > 0 && other == 0:
		return "right"
	case right > 0:
		return "noisy"
	case resolved > 0:
		return "wrong"
	}
	return "missing"
}

// reference returns the call reference of a site: a reference at the line
// of the site with the method of the site, the one whose callee ends in
// the method and starts at the column of the site first.
func reference(cg *callgraph.CallGraph, site Site) (callgraph.CallReference, bool) {
	var candidates []callgraph.CallReference
	for _, ns := range slices.Sorted(maps.Keys(cg.Nodes)) {
		for _, ref := range cg.Nodes[ns].CallsTo {
			if int(ref.Site.StartLine) == site.Line && (lastSegment(ref.CalleeNamespace) == site.Method || ref.Method == site.Method) {
				candidates = append(candidates, ref)
			}
		}
	}
	if len(candidates) == 0 {
		return callgraph.CallReference{}, false
	}
	score := func(r callgraph.CallReference) int {
		s := 0
		if lastSegment(r.CalleeNamespace) == site.Method {
			s += 2
		}
		if int(r.Site.StartColumn) == site.Col {
			s++
		}
		return -s
	}
	slices.SortStableFunc(candidates, func(a, b callgraph.CallReference) int { return score(a) - score(b) })
	return candidates[0], true
}

func evaluate(cg *callgraph.CallGraph, site Site) (string, string) {
	ref, ok := reference(cg, site)
	if !ok {
		return "missing", "no call reference"
	}
	got := fmt.Sprintf("%s %v", ref.CalleeNamespace, ref.Arguments)

	if site.Slot.Kind == "recv" {
		if strings.HasSuffix("//"+ref.CalleeNamespace, "//"+site.RecvType+"//"+site.Method) {
			return "right", got
		}
		return receiverOutcome(receiverTypes(ref), site), fmt.Sprintf("%s %v", got, receiverTypes(ref))
	}

	arg, found := slotArgument(ref.Arguments, site)
	if !found {
		return "missing", got
	}
	return outcome(arg.Values, site, cg.FileName), got
}

func slotArgument(args []callgraph.CallArgument, site Site) (callgraph.CallArgument, bool) {
	switch site.Slot.Kind {
	case "kw", "field":
		if arg, ok := callgraph.FindArgument(args, -1, site.Slot.Name); ok {
			return arg, true
		}
		if site.Slot.Kind == "kw" && site.Written >= 0 && site.Written < len(args) {
			return args[site.Written], true
		}
	case "pos":
		if site.Slot.Index < len(args) {
			return args[site.Slot.Index], true
		}
	case "prop":
		if site.Slot.Index < len(args) {
			if props, ok := properties(args[site.Slot.Index]); ok {
				return callgraph.FindArgument(props, -1, site.Slot.Name)
			}
		}
	}
	return callgraph.CallArgument{}, false
}

type tally struct{ n, right, noisy, wrong, missing int }

func (t *tally) add(o string) {
	t.n++
	switch o {
	case "right":
		t.right++
	case "noisy":
		t.noisy++
	case "wrong":
		t.wrong++
	default:
		t.missing++
	}
}

func (t tally) String() string {
	pct := func(x int) string {
		if t.n == 0 {
			return "-"
		}
		return fmt.Sprintf("%.1f%%", 100*float64(x)/float64(t.n))
	}
	return fmt.Sprintf("%5d | %5d %6s | %5d | %5d %6s | %5d", t.n, t.right, pct(t.right), t.noisy, t.wrong, pct(t.wrong), t.missing)
}

func tallyTable(tallies map[string]*tally) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-44s | %5s | %5s %6s | %5s | %5s %6s | %5s\n", "language pattern", "sites", "right", "", "noisy", "wrong", "", "miss")
	keys := make([]string, 0, len(tallies))
	for k := range tallies {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%-44s | %s\n", k, tallies[k])
	}
	return b.String()
}

type perfStat struct {
	files, failed, truncated, nodes, refs, args, values int
	bytes                                               int64
	parse, build, dfs                                   time.Duration
}

// TestPerf builds the call graph of every file of the corpus and reports
// the time, the size of the graphs, the truncated files and the Go
// allocations of the run.
func TestPerf(t *testing.T) {
	corpus := corpusDir(t)
	begin := time.Now()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	stats := map[string]*perfStat{}
	for _, s := range sources(t, corpus) {
		st := stats[s.family]
		if st == nil {
			st = &perfStat{}
			stats[s.family] = st
		}
		st.measure(s)
	}
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	var lines []string
	for _, f := range []string{"go", "python", "js", "java"} {
		if st := stats[f]; st != nil {
			lines = append(lines, fmt.Sprintf("%-6s %s", f, st))
		}
	}
	lines = append(lines, fmt.Sprintf("go-total-alloc=%.0fMiB wall=%.1fs", float64(after.TotalAlloc-before.TotalAlloc)/(1<<20), time.Since(begin).Seconds()))
	report := strings.Join(lines, "\n") + "\n"
	t.Log("\n" + report)
	if dir := os.Getenv(outEnv); dir != "" {
		f, err := os.OpenFile(filepath.Join(dir, "perf.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		require.NoError(t, err)
		_, err = f.WriteString(report)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}
}

func (st *perfStat) measure(s source) {
	st.files++
	ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
	defer cancel()
	start := time.Now()
	tree, size, err := parse(ctx, s)
	st.parse += time.Since(start)
	if err != nil {
		st.failed++
		return
	}
	st.bytes += int64(size)
	start = time.Now()
	cg, err := callgraph.Build(ctx, tree)
	st.build += time.Since(start)
	tree.Close()
	if err != nil {
		st.failed++
		return
	}
	if cg.LimitExceeded() {
		st.truncated++
	}
	start = time.Now()
	cg.DFS()
	st.dfs += time.Since(start)
	st.nodes += len(cg.Nodes)
	for _, n := range cg.Nodes {
		st.refs += len(n.CallsTo)
		for _, r := range n.CallsTo {
			st.args += len(r.Arguments)
			for _, a := range r.Arguments {
				st.values += len(a.Values)
			}
		}
	}
}

func (st *perfStat) String() string {
	return fmt.Sprintf("files=%d failed=%d truncated=%d MiB=%.1f parse=%.1fs build=%.1fs dfs=%.1fs nodes=%d refs=%d args=%d values=%d",
		st.files, st.failed, st.truncated, float64(st.bytes)/(1<<20), st.parse.Seconds(), st.build.Seconds(), st.dfs.Seconds(), st.nodes, st.refs, st.args, st.values)
}

// TestOuterLetOfACallback labels a slot that the corpus does not hold: an
// object that a callback writes to a let of the function around it. The
// call graph must read it.
func TestOuterLetOfACallback(t *testing.T) {
	cases := []struct {
		name    string
		source  string
		outcome string
	}{
		{
			name:    "one write in a callback",
			source:  "const jwt = require('jsonwebtoken');\ndescribe('x', () => {\n  let opts;\n  beforeEach(() => { opts = { algorithm: 'HS256' }; });\n  it('y', () => { jwt.sign({}, 'k', opts); });\n});\n",
			outcome: "right",
		},
		{
			name:   "two writes",
			source: "const jwt = require('jsonwebtoken');\ndescribe('x', () => {\n  let opts;\n  beforeEach(() => { opts = { algorithm: 'HS256' }; });\n  afterEach(() => { opts = { algorithm: 'none' }; });\n  it('y', () => { jwt.sign({}, 'k', opts); });\n});\n",
		},
	}
	language, err := lang.NewJavascriptLanguage()
	require.NoError(t, err)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree, err := parser.ParseBytes(context.Background(), language, []byte(tc.source), parser.WithFileName("a.js"))
			require.NoError(t, err)
			defer tree.Close()
			o := &oracle{lang: "js", syn: syntaxes["js"], src: []byte(tc.source), root: tree.Tree().RootNode()}
			var sites []Site
			o.label(o.root, "a.js", &sites)
			labelled := slices.DeleteFunc(sites, func(s Site) bool { return s.Class == "dynamic" || s.Class == "absent" })
			if tc.outcome == "" {
				assert.Empty(t, labelled)
				return
			}
			require.Len(t, labelled, 1)
			assert.Equal(t, "var-outer", labelled[0].Via)
			cg, err := callgraph.Build(context.Background(), tree)
			require.NoError(t, err)
			outcome, got := evaluate(cg, labelled[0])
			assert.Equal(t, tc.outcome, outcome, got)
		})
	}
}
