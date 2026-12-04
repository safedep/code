//go:build callargs

package callargs

import (
	"slices"
	"strings"

	"github.com/safedep/code/pkg/ts"
	sitter "github.com/smacker/go-tree-sitter"
)

// The oracle reads the syntax tree with no help from the call graph. It
// finds each call site of a spec and labels the wanted value of each slot
// when the value is a literal, a call of an imported name, a qualified
// name of an imported name, or a name with one such write in the same
// function or at file level. Any other slot is dynamic and is no site.

type syntax struct {
	calls     map[string][2]string // node type: callee field, arguments field
	news      map[string][2]string // node type: type field, arguments field
	literals  map[string]bool
	members   map[string][2]string // node type: object field, name field
	functions map[string]bool
	wrappers  map[string]bool // the value is the first named child
	objects   map[string]bool
	defs      map[string]bool // named definitions of functions and classes
	instance  map[string]bool
}

var syntaxes = map[string]*syntax{
	"go": {
		calls:     map[string][2]string{"call_expression": {"function", "arguments"}},
		literals:  set("int_literal", "float_literal", "interpreted_string_literal", "raw_string_literal", "rune_literal", "true", "false"),
		members:   map[string][2]string{"selector_expression": {"operand", "field"}},
		functions: set("function_declaration", "method_declaration", "func_literal"),
		wrappers:  set("parenthesized_expression", "literal_element"),
		defs:      set("function_declaration", "type_spec"),
	},
	"python": {
		calls:     map[string][2]string{"call": {"function", "arguments"}},
		literals:  set("integer", "float", "string", "true", "false", "none"),
		members:   map[string][2]string{"attribute": {"object", "attribute"}},
		functions: set("function_definition", "lambda"),
		wrappers:  set("parenthesized_expression"),
		objects:   set("dictionary"),
		defs:      set("function_definition", "class_definition"),
		instance:  set("self", "cls"),
	},
	"js": {
		calls:     map[string][2]string{"call_expression": {"function", "arguments"}},
		news:      map[string][2]string{"new_expression": {"constructor", "arguments"}},
		literals:  set("string", "number", "true", "false", "null"),
		members:   map[string][2]string{"member_expression": {"object", "property"}},
		functions: set("function_declaration", "function_expression", "arrow_function", "method_definition", "generator_function_declaration", "generator_function", "function"),
		wrappers:  set("parenthesized_expression", "as_expression", "satisfies_expression", "non_null_expression", "await_expression"),
		objects:   set("object"),
		defs:      set("function_declaration", "class_declaration", "generator_function_declaration"),
		instance:  set("this"),
	},
	"java": {
		calls:     map[string][2]string{"method_invocation": {"", "arguments"}},
		news:      map[string][2]string{"object_creation_expression": {"type", "arguments"}},
		literals:  set("decimal_integer_literal", "hex_integer_literal", "string_literal", "true", "false", "character_literal"),
		members:   map[string][2]string{"field_access": {"object", "field"}},
		functions: set("method_declaration", "constructor_declaration", "lambda_expression"),
		wrappers:  set("parenthesized_expression"),
		defs:      set("method_declaration", "class_declaration"),
		instance:  set("this"),
	},
}

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

type label struct {
	Class string // direct, local, file
	Shape string // literal, call, qualified
	Want  string
}

type oracle struct {
	lang string
	syn  *syntax
	src  []byte
	root *sitter.Node
}

func (o *oracle) text(n *sitter.Node) string { return n.Content(o.src) }

func compact(s string) string { return strings.Join(strings.Fields(s), "") }

func (o *oracle) unwrap(n *sitter.Node) *sitter.Node {
	for n != nil && o.syn.wrappers[n.Type()] && n.NamedChildCount() > 0 {
		n = n.NamedChild(0)
	}
	return n
}

// namedChildren returns the named children of n that are no comment.
func namedChildren(n *sitter.Node) []*sitter.Node {
	return slices.DeleteFunc(ts.NamedChildren(n), func(c *sitter.Node) bool {
		switch c.Type() {
		case "comment", "line_comment", "block_comment":
			return true
		}
		return false
	})
}

// label appends the sites of each call below n to sites.
func (o *oracle) label(n *sitter.Node, rel string, sites *[]Site) {
	o.visit(n, rel, sites)
	for _, c := range ts.NamedChildren(n) {
		o.label(c, rel, sites)
	}
}

// callSite is a call, an object creation or a Go composite literal, with
// the callee as the source writes it.
type callSite struct {
	kind, callee, method string
	args, recv           *sitter.Node
}

func (o *oracle) callSite(n *sitter.Node) (callSite, bool) {
	t := n.Type()
	if fields, ok := o.syn.calls[t]; ok {
		return o.call(n, fields[1])
	}
	if fields, ok := o.syn.news[t]; ok {
		typ := n.ChildByFieldName(fields[0])
		if typ == nil {
			return callSite{}, false
		}
		callee := compact(o.text(typ))
		return callSite{kind: "new", callee: callee, method: lastName(callee), args: n.ChildByFieldName(fields[1])}, true
	}
	if o.lang == "go" && t == "composite_literal" {
		typ, body := n.ChildByFieldName("type"), n.ChildByFieldName("body")
		if typ == nil || body == nil {
			return callSite{}, false
		}
		callee := compact(o.text(typ))
		return callSite{kind: "literal", callee: callee, method: lastName(callee), args: body}, true
	}
	return callSite{}, false
}

func (o *oracle) call(n *sitter.Node, argsField string) (callSite, bool) {
	site := callSite{kind: "call", args: n.ChildByFieldName(argsField)}
	if o.lang == "java" {
		name := n.ChildByFieldName("name")
		if name == nil {
			return callSite{}, false
		}
		site.method = o.text(name)
		site.callee = site.method
		if object := n.ChildByFieldName("object"); object != nil {
			site.callee = compact(o.text(object)) + "." + site.method
			site.recv = object
		}
		return site, true
	}
	fn := o.unwrap(n.ChildByFieldName(o.syn.calls[n.Type()][0]))
	if fn == nil {
		return callSite{}, false
	}
	_, last, ok := o.chain(fn)
	if !ok {
		if m, member := o.syn.members[fn.Type()]; member {
			if nm := fn.ChildByFieldName(m[1]); nm != nil {
				last, ok = o.text(nm), true
			}
		}
	}
	if !ok {
		return callSite{}, false
	}
	site.callee, site.method = compact(o.text(fn)), last
	return site, true
}

func lastName(callee string) string { return callee[strings.LastIndex(callee, ".")+1:] }

func (o *oracle) visit(n *sitter.Node, rel string, sites *[]Site) {
	cs, ok := o.callSite(n)
	if !ok || len(cs.callee) > 200 {
		return
	}
	for _, sp := range specs {
		if sp.lang != o.lang || sp.kind != cs.kind || !sp.callee.MatchString(cs.callee) {
			continue
		}
		base := Site{
			Lang: o.lang, File: rel, Line: int(n.StartPoint().Row) + 1, Col: int(n.StartPoint().Column) + 1,
			Callee: cs.callee, Method: cs.method, Kind: cs.kind,
		}
		if len(sp.recv) > 0 {
			typ, ok := o.declaredType(n, cs.recv)
			if !ok || !slices.Contains(sp.recv, typ) {
				continue
			}
			base.RecvType = typ
			link := base
			link.Slot, link.Class, link.Shape, link.Want = slot{Kind: "recv"}, "local", "type", typ
			*sites = append(*sites, link)
		}
		if cs.args == nil {
			continue
		}
		for _, sl := range sp.slots {
			site, ok := o.slotSite(base, sl, cs.args)
			if !ok && site.Class == "absent" {
				continue
			}
			if !ok {
				site.Class = "dynamic"
			}
			*sites = append(*sites, site)
		}
	}
}

// declaredType returns the simple name of the declared type of a Java
// receiver that is a name: a local variable, a parameter or a field.
func (o *oracle) declaredType(at, recv *sitter.Node) (string, bool) {
	if recv == nil {
		return "", false
	}
	name := o.text(recv)
	if recv.Type() == "field_access" {
		object, field := recv.ChildByFieldName("object"), recv.ChildByFieldName("field")
		if object == nil || field == nil || o.text(object) != "this" {
			return "", false
		}
		name = o.text(field)
	} else if recv.Type() != "identifier" {
		return "", false
	}
	var found []string
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		switch n.Type() {
		case "local_variable_declaration", "field_declaration":
			typ := n.ChildByFieldName("type")
			for _, d := range ts.NamedChildren(n) {
				if d.Type() != "variable_declarator" {
					continue
				}
				if nm := d.ChildByFieldName("name"); nm != nil && o.text(nm) == name && typ != nil {
					found = append(found, o.text(typ))
				}
			}
		case "formal_parameter":
			typ, nm := n.ChildByFieldName("type"), n.ChildByFieldName("name")
			if typ != nil && nm != nil && o.text(nm) == name {
				found = append(found, o.text(typ))
			}
		}
		for _, c := range ts.NamedChildren(n) {
			walk(c)
		}
	}
	if fn := o.enclosingFunction(at); fn != nil {
		walk(fn)
	}
	if len(found) == 0 {
		var fields func(n *sitter.Node)
		fields = func(n *sitter.Node) {
			if o.syn.functions[n.Type()] {
				return
			}
			if n.Type() == "field_declaration" {
				walk(n)
				return
			}
			for _, c := range ts.NamedChildren(n) {
				fields(c)
			}
		}
		fields(o.root)
	}
	if len(found) == 0 {
		return "", false
	}
	typ := found[0]
	for _, f := range found {
		if f != typ {
			return "", false
		}
	}
	if i := strings.Index(typ, "<"); i >= 0 {
		typ = typ[:i]
	}
	if typ == "var" {
		return "", false
	}
	return lastName(typ), true
}

// slotSite labels one slot of a call. ok is false for a slot whose value
// is dynamic, and for a slot that the call does not pass, which has the
// class absent.
func (o *oracle) slotSite(base Site, sl slot, args *sitter.Node) (site Site, ok bool) {
	site = base
	site.Slot = sl
	site.Written = -1
	list := namedChildren(args)

	if sl.Kind == "field" {
		return o.fieldSite(site, sl, list)
	}

	// The position of a positional argument is not known after a splat.
	splatAt := len(list)
	for i, a := range list {
		switch a.Type() {
		case "list_splat", "dictionary_splat", "spread_element", "variadic_argument":
			splatAt = min(splatAt, i)
		}
	}

	var value *sitter.Node
	index := sl.Index
	if sl.Kind == "kw" {
		for i, a := range list {
			if a.Type() != "keyword_argument" {
				continue
			}
			if nm := a.ChildByFieldName("name"); nm != nil && o.text(nm) == sl.Name {
				value, site.Written = a.ChildByFieldName("value"), i
			}
		}
		if value == nil {
			if splatAt < len(list) || index < 0 {
				site.Class = "absent"
				return site, false
			}
			site.Slot = slot{Kind: "pos", Index: index}
		}
	}
	if value == nil {
		if index == -1 {
			index = len(list) - 1
			site.Slot.Index = index
		}
		if index < 0 || index >= len(list) || index >= splatAt || list[index].Type() == "keyword_argument" {
			site.Class = "absent"
			return site, false
		}
		value = list[index]
		site.Written = index
	}

	if sl.Kind == "prop" {
		object := o.unwrap(value)
		site.Via = "literal"
		if object != nil && object.Type() == "identifier" {
			v, class, ok := o.lookup(object, o.text(object))
			if !ok {
				return site, false
			}
			object, site.Via = o.unwrap(v), "var-"+class
		}
		if object == nil || !o.syn.objects[object.Type()] {
			return site, false
		}
		v, ok := o.property(object, sl.Name)
		if !ok {
			site.Class = "absent"
			return site, false
		}
		value = v
	}
	return o.labelled(site, value)
}

func (o *oracle) fieldSite(site Site, sl slot, list []*sitter.Node) (Site, bool) {
	for _, el := range list {
		if el.Type() != "keyed_element" || el.NamedChildCount() < 2 {
			continue
		}
		if compact(o.text(el.NamedChild(0))) != sl.Name {
			continue
		}
		return o.labelled(site, el.NamedChild(1))
	}
	site.Class = "absent"
	return site, false
}

func (o *oracle) labelled(site Site, value *sitter.Node) (Site, bool) {
	l, ok := o.classify(value, 0)
	if !ok {
		return site, false
	}
	site.Class, site.Shape, site.Want = l.Class, l.Shape, l.Want
	return site, true
}

func (o *oracle) enclosingFunction(n *sitter.Node) *sitter.Node {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if o.syn.functions[p.Type()] {
			return p
		}
	}
	return nil
}

// binding is one write of a name. value is nil for a write whose value the
// oracle does not read, as a loop variable. decl marks a declarator, and
// bare a let or a var of JavaScript with no value.
type binding struct {
	value *sitter.Node
	bare  bool
	decl  bool
}

// bindings returns the writes of name below scope, with no step into a
// nested function. param reports that name is a parameter of scope.
func (o *oracle) bindings(scope *sitter.Node, name string) (out []binding, param bool) {
	var walk func(n *sitter.Node, top bool)
	walk = func(n *sitter.Node, top bool) {
		if !top && o.syn.functions[n.Type()] {
			return
		}
		o.bind(n, name, &out)
		for _, c := range ts.NamedChildren(n) {
			walk(c, false)
		}
	}
	if !o.syn.functions[scope.Type()] {
		walk(scope, true)
		return out, false
	}
	for i := range int(scope.ChildCount()) {
		c := scope.Child(i)
		field := scope.FieldNameForChild(i)
		if field == "body" {
			continue
		}
		parameters := field == "parameters" || field == "parameter" || field == "receiver" ||
			c.Type() == "identifier" && field != "name" || c.Type() == "inferred_parameters" || c.Type() == "formal_parameters"
		if parameters && o.holdsName(c, name) {
			param = true
		}
	}
	if body := scope.ChildByFieldName("body"); body != nil {
		walk(body, true)
	}
	return out, param
}

// holdsName reports whether a parameter list holds name. The type and the
// default of a parameter name no parameter.
func (o *oracle) holdsName(n *sitter.Node, name string) bool {
	if n.Type() == "identifier" && o.text(n) == name {
		return true
	}
	for i := range int(n.ChildCount()) {
		c := n.Child(i)
		if !c.IsNamed() {
			continue
		}
		if f := n.FieldNameForChild(i); f == "type" || f == "value" {
			continue
		}
		if o.holdsName(c, name) {
			return true
		}
	}
	return false
}

func (o *oracle) isName(n *sitter.Node, name string) bool {
	return n != nil && n.Type() == "identifier" && o.text(n) == name
}

// bind adds the write that node makes to name, if any.
func (o *oracle) bind(n *sitter.Node, name string, out *[]binding) {
	add := func(v *sitter.Node) { *out = append(*out, binding{value: v}) }
	switch n.Type() {
	case "short_var_declaration", "assignment":
		o.bindPairs(n.ChildByFieldName("left"), n.ChildByFieldName("right"), name, add)
	case "named_expression":
		o.bindPairs(n.ChildByFieldName("name"), n.ChildByFieldName("value"), name, add)
	case "assignment_statement":
		if op := n.ChildByFieldName("operator"); op != nil && o.text(op) != "=" {
			if l := n.ChildByFieldName("left"); l != nil && o.holdsBareName(l, name) {
				add(nil)
			}
			return
		}
		o.bindPairs(n.ChildByFieldName("left"), n.ChildByFieldName("right"), name, add)
	case "var_spec", "const_spec":
		o.bindSpec(n, name, add)
	case "variable_declarator":
		nameNode, value := n.ChildByFieldName("name"), n.ChildByFieldName("value")
		switch {
		case o.isName(nameNode, name) && value != nil:
			*out = append(*out, binding{value: value, decl: true})
		case o.isName(nameNode, name) && o.lang == "js" && o.rebindable(n):
			*out = append(*out, binding{bare: true, decl: true})
		case o.isName(nameNode, name) && o.lang != "java":
			add(nil)
		case nameNode != nil && nameNode.Type() != "identifier" && o.holdsBareName(nameNode, name):
			add(nil)
		}
	case "assignment_expression":
		left := n.ChildByFieldName("left")
		if op := n.ChildByFieldName("operator"); op != nil && o.text(op) != "=" {
			if o.isName(left, name) {
				add(nil)
			}
			return
		}
		if o.isName(left, name) {
			add(n.ChildByFieldName("right"))
		} else if left != nil && (left.Type() == "array_pattern" || left.Type() == "object_pattern") && o.holdsBareName(left, name) {
			add(nil)
		}
	case "augmented_assignment", "augmented_assignment_expression", "update_expression", "inc_statement", "dec_statement":
		if o.holdsBareName(n, name) {
			add(nil)
		}
	case "range_clause", "receive_statement", "for_statement", "for_in_statement", "for_in_clause", "enhanced_for_statement", "with_item", "catch_clause", "resource", "type_switch_statement":
		if target := firstField(n, "left", "name", "alias", "parameter"); target != nil && o.holdsBareName(target, name) {
			add(nil)
		}
	case "as_pattern", "catch_formal_parameter", "global_statement", "nonlocal_statement":
		if o.holdsBareName(n, name) {
			add(nil)
		}
	}
}

func firstField(n *sitter.Node, fields ...string) *sitter.Node {
	for _, f := range fields {
		if c := n.ChildByFieldName(f); c != nil {
			return c
		}
	}
	return nil
}

// bindPairs adds the write of name in left = right, where left can be a
// list of names. A list of names with no list of values of the same
// length gives a write with no value.
func (o *oracle) bindPairs(left, right *sitter.Node, name string, add func(*sitter.Node)) {
	if left == nil {
		return
	}
	if o.isName(left, name) {
		add(right)
		return
	}
	if left.Type() != "expression_list" && left.Type() != "pattern_list" && left.Type() != "tuple_pattern" {
		return
	}
	names := namedChildren(left)
	var values []*sitter.Node
	if right != nil && (right.Type() == "expression_list" || right.Type() == "tuple") {
		values = namedChildren(right)
	}
	for i, l := range names {
		if !o.isName(l, name) {
			continue
		}
		if len(values) == len(names) {
			add(values[i])
		} else {
			add(nil)
		}
	}
}

func (o *oracle) bindSpec(n *sitter.Node, name string, add func(*sitter.Node)) {
	value := n.ChildByFieldName("value")
	var names []*sitter.Node
	for i := range int(n.ChildCount()) {
		if n.FieldNameForChild(i) == "name" {
			names = append(names, n.Child(i))
		}
	}
	var values []*sitter.Node
	if value != nil {
		values = namedChildren(value)
	}
	for i, l := range names {
		if !o.isName(l, name) {
			continue
		}
		switch {
		case value == nil && n.Type() == "var_spec":
			// var x T declares and gives no value.
		case len(values) == len(names):
			add(values[i])
		default:
			add(nil)
		}
	}
}

// holdsBareName reports whether name is an identifier below n that is no
// part of a member.
func (o *oracle) holdsBareName(n *sitter.Node, name string) bool {
	if n.Type() == "identifier" {
		return o.text(n) == name
	}
	if _, member := o.syn.members[n.Type()]; member || o.syn.functions[n.Type()] {
		return false
	}
	for _, c := range ts.NamedChildren(n) {
		if o.holdsBareName(c, name) {
			return true
		}
	}
	return false
}

// lookup returns the one value of a name and the class of the scope that
// holds it. ok is false for a parameter, for a name with more than one
// write, and for a name with no write in the file.
func (o *oracle) lookup(at *sitter.Node, name string) (value *sitter.Node, class string, ok bool) {
	for fn := o.enclosingFunction(at); fn != nil; fn = o.enclosingFunction(fn) {
		found, param := o.bindings(fn, name)
		if param || len(found) > 1 {
			return nil, "", false
		}
		if len(found) == 1 && found[0].bare {
			value, ok := o.callbackWrite(fn, name)
			return value, "outer", ok
		}
		if len(found) == 1 && found[0].value == nil {
			return nil, "", false
		}
		if len(found) == 1 {
			return found[0].value, "local", true
		}
	}
	found, _ := o.bindings(o.root, name)
	if len(found) == 1 && found[0].bare {
		value, ok := o.callbackWrite(o.root, name)
		return value, "outer", ok
	}
	if len(found) == 1 && found[0].value != nil {
		return found[0].value, "file", true
	}
	return nil, "", false
}

// rebindable reports that a declarator is a let or a var of JavaScript.
func (o *oracle) rebindable(declarator *sitter.Node) bool {
	parent := declarator.Parent()
	if parent == nil {
		return false
	}
	if parent.Type() == "variable_declaration" {
		return true
	}
	first := parent.Child(0)
	return first != nil && o.text(first) == "let"
}

// callbackWrite returns the one value that the nested functions of scope
// write to name, for a let or a var of scope with no value, as cfg in
// let cfg; beforeEach(() => { cfg = {...} }). A nested function that takes
// or declares the name holds another name. ok is false for no write, for
// more than one write, and for a write whose value the oracle does not
// read.
func (o *oracle) callbackWrite(scope *sitter.Node, name string) (*sitter.Node, bool) {
	var writes []binding
	var walk func(n *sitter.Node, nested bool)
	walk = func(n *sitter.Node, nested bool) {
		if n != scope && o.syn.functions[n.Type()] {
			found, param := o.bindings(n, name)
			if param || slices.ContainsFunc(found, func(b binding) bool { return b.decl || b.value == nil }) {
				return
			}
			nested = true
		}
		if nested {
			o.bind(n, name, &writes)
		}
		for _, c := range ts.NamedChildren(n) {
			walk(c, nested)
		}
	}
	walk(scope, false)
	if len(writes) != 1 || writes[0].value == nil {
		return nil, false
	}
	return writes[0].value, true
}

// bound reports whether the file writes the name anywhere, or takes it as
// a parameter, or defines it. A name that is not bound is an import or a
// global.
func (o *oracle) bound(at *sitter.Node, name string) bool {
	if o.syn.instance[name] {
		return true
	}
	for fn := o.enclosingFunction(at); fn != nil; fn = o.enclosingFunction(fn) {
		found, param := o.bindings(fn, name)
		if param || len(found) > 0 {
			return true
		}
	}
	if found, _ := o.bindings(o.root, name); len(found) > 0 {
		return true
	}
	return o.defined(o.root, name)
}

func (o *oracle) defined(n *sitter.Node, name string) bool {
	if o.syn.defs[n.Type()] {
		if nm := n.ChildByFieldName("name"); nm != nil && o.text(nm) == name {
			return true
		}
	}
	for _, c := range ts.NamedChildren(n) {
		if o.defined(c, name) {
			return true
		}
	}
	return false
}

// chain returns the root name and the last name of a member chain, as
// tls and VersionTLS12 for tls.VersionTLS12. ok is false when the root is
// no name.
func (o *oracle) chain(n *sitter.Node) (root, last string, ok bool) {
	n = o.unwrap(n)
	if n == nil {
		return "", "", false
	}
	if n.Type() == "identifier" || n.Type() == "type_identifier" {
		t := o.text(n)
		return t, t, true
	}
	fields, member := o.syn.members[n.Type()]
	if !member {
		return "", "", false
	}
	object, name := n.ChildByFieldName(fields[0]), n.ChildByFieldName(fields[1])
	if object == nil || name == nil {
		return "", "", false
	}
	root, _, ok = o.chain(object)
	return root, o.text(name), ok
}

func plainString(n *sitter.Node) bool {
	for _, c := range ts.NamedChildren(n) {
		switch c.Type() {
		case "interpolation", "template_substitution":
			return false
		}
	}
	return true
}

// classify labels the value of an expression.
func (o *oracle) classify(n *sitter.Node, depth int) (label, bool) {
	n = o.unwrap(n)
	if n == nil || depth > 3 {
		return label{}, false
	}
	t := n.Type()
	switch {
	case o.syn.literals[t]:
		if !plainString(n) {
			return label{}, false
		}
		return label{Class: "direct", Shape: "literal", Want: o.text(n)}, true
	case t == "identifier", t == "shorthand_property_identifier":
		return o.classifyName(n, depth)
	}
	if _, isCall := o.syn.calls[t]; isCall {
		return o.classifyCall(n)
	}
	if _, member := o.syn.members[t]; member {
		root, last, ok := o.chain(n)
		if !ok || o.bound(n, root) {
			return label{}, false
		}
		return label{Class: "direct", Shape: "qualified", Want: last}, true
	}
	return label{}, false
}

func (o *oracle) classifyName(n *sitter.Node, depth int) (label, bool) {
	value, class, ok := o.lookup(n, o.text(n))
	if !ok {
		return label{}, false
	}
	l, ok := o.classify(value, depth+1)
	if !ok {
		return label{}, false
	}
	if l.Class == "direct" || class == "file" {
		l.Class = class
	}
	return l, true
}

func (o *oracle) classifyCall(n *sitter.Node) (label, bool) {
	var root, last string
	var ok bool
	if o.lang == "java" {
		object, name := n.ChildByFieldName("object"), n.ChildByFieldName("name")
		if object == nil || name == nil {
			return label{}, false
		}
		root, _, ok = o.chain(object)
		last = o.text(name)
	} else {
		root, last, ok = o.chain(n.ChildByFieldName(o.syn.calls[n.Type()][0]))
	}
	if !ok || o.bound(n, root) {
		return label{}, false
	}
	return label{Class: "direct", Shape: "call", Want: last}, true
}

// property returns the value of a named property of an object literal.
// A spread makes the object dynamic.
func (o *oracle) property(object *sitter.Node, name string) (*sitter.Node, bool) {
	var found *sitter.Node
	for _, child := range namedChildren(object) {
		switch child.Type() {
		case "pair":
			key := child.ChildByFieldName("key")
			if key != nil && strings.Trim(o.text(key), "'\"`") == name {
				found = child.ChildByFieldName("value")
			}
		case "shorthand_property_identifier":
			if o.text(child) == name {
				found = child
			}
		case "spread_element", "dictionary_splat":
			return nil, false
		}
	}
	return found, found != nil
}
