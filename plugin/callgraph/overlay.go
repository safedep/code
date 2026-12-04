package callgraph

import (
	"slices"
	"strconv"
	"strings"

	"github.com/safedep/code/pkg/ts"
	sitter "github.com/smacker/go-tree-sitter"
)

const (
	// maxOverlayNodes and maxOverlayObjects limit the names and the objects
	// of the overlay of one file. Past them the build records
	// TruncationLocalValues. A binding takes a node for its name and one for
	// each value that no other name shares, so the overlay holds about
	// 10,000 bindings.
	maxOverlayNodes   = 20000
	maxOverlayObjects = 5000

	// maxLocalValues limits the distinct values of one local name or of one
	// property of a recorded object. A crypto parameter gets a few values
	// in real code. A name with more writes is an accumulator, as msg in a
	// switch of 20 messages, its values tell nothing, and a call that
	// passes it four times would copy each value four times. Past the
	// limit the name gives no value. It is a limit of the model, as the
	// limits below, so it records nothing: ordinary code hits it, and a
	// record would mark such a file as partial.
	maxLocalValues = 16

	// maxObjectProperties limits the properties of one object over all
	// its levels, and maxPropertyDepth their nesting. maxArgumentValues
	// limits the values of one argument or property, in every language: an
	// argument with more values gives none. It is higher than
	// maxLocalValues, because the operands of an expression add their
	// values. These are limits of the model, not of the resources: the
	// build drops the rest with no record, so a dropped value reads as
	// missing, never as wrong.
	maxObjectProperties = 256
	maxPropertyDepth    = 3
	maxArgumentValues   = 32

	// maxAttachedProperties limits the properties that the arguments of one
	// file hold, over all levels. A call that passes a name shares the
	// object of the name, but a consumer that walks the arguments pays for
	// each copy. Past it the build records TruncationLocalValues.
	maxAttachedProperties = 100000
)

// scopeID numbers an overlay scope of a file. The file is fileScope. A
// function past maxScopeDepth nested scopes gets noScope, and its names
// give no overlay value.
type scopeID int32

const (
	fileScope scopeID = 0
	noScope   scopeID = -1

	// maxScopeDepth limits the nesting of overlay scopes. A chain of
	// thousands of nested callbacks would make each lookup walk the whole
	// chain.
	maxScopeDepth = 64
)

// overlayScope is a scope of the overlay: its parent scope, its depth and
// the namespace of the call graph that runs in it, for the records.
type overlayScope struct {
	parent    scopeID
	depth     int32
	namespace string
}

// valueOverlay holds the values that the local names of a file bind, as
// 2048 for bits in bits := 2048. Only the values of arguments read it. A
// binding in the main assignment graph would change the callee of a call
// on the name, as client//Do for client.Do(), and plugin/indexer relies on
// that callee.
//
// Block scope is not modelled. A name of an inner block shares the key of
// its function, and a name with two writes has two values. Known gaps, each
// one a missing or an outer value: a name that a Python comprehension, a
// local function or class, a Python def or import declares, a pattern
// deeper than maxPatternDepth, and a global or nonlocal statement. Past
// maxOverlayNodes a Go name that may hide an import gives no import value.
type valueOverlay struct {
	graph *assignmentGraph

	// scopes are the scopes of the file, by scopeID. A key of the graph is
	// the scope and the name, as 3//bits.
	scopes []overlayScope

	// objects hold the properties of the objects that the local names
	// hold, by the key of the name. A call that passes a name shares the
	// slice.
	objects map[string]*object

	// saturated holds the keys of the names and the objects past
	// maxLocalValues, and of the Go names that a write of unknown value
	// sets. They give no value.
	saturated map[string]bool

	// hides holds, for the key of a declaration that hides a name of the
	// assignment graph, as a parameter of the name of an outer variable,
	// the namespace of the binding that it hides. written holds each
	// binding of the assignment graph and each scope that writes it: such a
	// scope does not hide the binding, as two callbacks of one namespace
	// share it.
	hides   map[string]string
	written map[scopedBinding]bool

	// namesFull and objectsFull mark an overlay past maxOverlayNodes or
	// maxOverlayObjects. A declaration past the limit is lost, so the
	// overlay can no longer tell a local name from an outer one, and it
	// gives nothing more.
	namesFull, objectsFull bool
}

// newValueOverlay makes the overlay of a file, with the file scope.
func newValueOverlay(cg *CallGraph) *valueOverlay {
	graph := newAssignmentGraph(&cg.truncations, cg.profile.literals)
	graph.limit, graph.limitKind = maxOverlayNodes, TruncationLocalValues
	return &valueOverlay{
		graph:     graph,
		scopes:    []overlayScope{{namespace: cg.FileName}},
		saturated: make(map[string]bool),
		hides:     make(map[string]string),
		written:   make(map[scopedBinding]bool),
	}
}

// scopedBinding is a binding of the assignment graph and a scope that
// writes it.
type scopedBinding struct {
	namespace string
	scope     scopeID
}

// scopeOf returns the scope of a key of the graph.
func (o *valueOverlay) scopeOf(key string) (scopeID, bool) {
	id, _, ok := strings.Cut(key, namespaceSeparator)
	if !ok {
		return noScope, false
	}
	scope, err := strconv.ParseInt(id, 10, 32)
	if err != nil || scope < 0 || scope >= int64(len(o.scopes)) {
		return noScope, false
	}
	return scopeID(scope), true
}

// newScope adds a scope below parent, or gives noScope past maxScopeDepth.
func (o *valueOverlay) newScope(parent scopeID, namespace string) scopeID {
	if parent == noScope || o.scopes[parent].depth >= maxScopeDepth {
		return noScope
	}
	o.scopes = append(o.scopes, overlayScope{parent: parent, depth: o.scopes[parent].depth + 1, namespace: namespace})
	return scopeID(len(o.scopes) - 1)
}

// key returns the key of a name in a scope.
func (o *valueOverlay) key(scope scopeID, name string) string {
	return strconv.Itoa(int(scope)) + namespaceSeparator + name
}

// truncate records TruncationLocalValues. The record names the namespace
// of the call graph, not the key of the overlay.
func (o *valueOverlay) truncate(key string, nameNode *sitter.Node) {
	namespace := key
	if scope, ok := o.scopeOf(key); ok {
		_, name, _ := strings.Cut(key, namespaceSeparator)
		namespace = o.scopes[scope].namespace + namespaceSeparator + name
	}
	o.graph.truncations.add(TruncationLocalValues, namespace, nameNode)
}

// roomForNames reports that the graph can take the namespaces that it does
// not hold. Past maxOverlayNodes it marks the overlay full.
func (o *valueOverlay) roomForNames(key string, nameNode *sitter.Node, namespaces ...string) bool {
	if o.namesFull {
		return false
	}
	missing := 0
	for _, namespace := range namespaces {
		if _, exists := o.graph.Assignments[namespace]; !exists {
			missing++
		}
	}
	if len(o.graph.Assignments)+missing > maxOverlayNodes {
		o.namesFull = true
		o.truncate(key, nameNode)
		return false
	}
	return true
}

// declare adds a local name with no value.
func (o *valueOverlay) declare(key string, nameNode *sitter.Node) {
	if o.roomForNames(key, nameNode, key) {
		o.graph.addNode(key, nameNode)
	}
}

// bind adds value to the values of key. A value that is the name itself,
// as n in n = n * 2, adds nothing, so the name does not alias itself.
func (o *valueOverlay) bind(key string, nameNode *sitter.Node, value *assignmentNode) {
	if value.Namespace == key || o.saturated[key] {
		return
	}
	if node, exists := o.graph.Assignments[key]; exists && len(node.AssignedTo) >= maxLocalValues && !slices.Contains(node.AssignedTo, value.Namespace) {
		o.saturated[key] = true
		return
	}
	if !o.roomForNames(key, nameNode, key, value.Namespace) {
		return
	}
	o.graph.addAssignment(key, nameNode, value.Namespace, nil)
	if target := o.graph.Assignments[value.Namespace]; !target.known() {
		target.syntax = value.syntax
	}
}

// local finds a local name in the scope chain of scope.
func (o *valueOverlay) local(name string, scope scopeID) (*assignmentNode, bool) {
	if o == nil || o.namesFull || scope == noScope {
		return nil, false
	}
	var buffer [128]byte
	for {
		key := append(strconv.AppendInt(buffer[:0], int64(scope), 10), namespaceSeparator...)
		key = append(key, name...)
		if node, exists := o.graph.Assignments[string(key)]; exists {
			return node, true
		}
		if scope == fileScope {
			return nil, false
		}
		scope = o.scopes[scope].parent
	}
}

// localValues returns the values of an expression that is a local name of
// the overlay: the values of the overlay, or no value for a name with no
// value that hides an import. It reports false for any other expression,
// which keeps the values of the assignment graph.
func (cg *CallGraph) localValues(expression *sitter.Node, treeData []byte, currentNamespace string, scope scopeID) ([]*assignmentNode, bool) {
	o := cg.locals
	if o == nil || !cg.profile.localValues || expression == nil || expression.Type() != "identifier" {
		return nil, false
	}
	name := expression.Content(treeData)
	node, ok := o.local(name, scope)
	hasValues := ok && len(node.AssignedTo) > 0 && !o.saturated[node.Namespace]
	switch {
	case cg.hidesImport(name, currentNamespace, scope):
		if hasValues {
			return o.graph.resolve(node.Namespace), true
		}
		return []*assignmentNode{}, true
	case hasValues:
		return o.graph.resolve(node.Namespace), true
	}
	return nil, false
}

// hidesImport reports that name may be a local name that hides an import
// of the same name, as rand in func f(rand io.Reader) when the file
// imports crypto/rand: the overlay binds it in the scope chain, or the
// overlay is full and cannot tell. It holds for a language whose overlay
// gives values only, because an import of JavaScript or Python is a
// declaration of its own.
func (cg *CallGraph) hidesImport(name, currentNamespace string, scope scopeID) bool {
	o := cg.locals
	if o == nil || !cg.profile.localValues {
		return false
	}
	if !o.namesFull && scope != noScope {
		if _, local := o.local(name, scope); !local {
			return false
		}
	}
	return cg.importName(name, currentNamespace)
}

// importName reports that the assignment graph resolves name to an import.
func (cg *CallGraph) importName(name, currentNamespace string) bool {
	binding, ok := searchSymbolInScopeChain(name, currentNamespace, cg)
	return ok && cg.imported(binding.Namespace)
}

// record adds the properties of an object that key holds. A second write
// merges its properties into the first ones: a property of both writes
// has the values of both, as a name with two writes has. An object with a
// property past maxLocalValues gives no property.
func (o *valueOverlay) record(key string, nameNode *sitter.Node, value *object) {
	if o.saturated[key] || !o.roomForObject(key, nameNode) || !o.roomForNames(key, nameNode, key) {
		return
	}
	o.graph.addNode(key, nameNode)
	if existing := o.objects[key]; existing != nil {
		merged, saturated := mergeProperties(existing.properties, value.properties)
		if saturated {
			o.saturated[key] = true
			delete(o.objects, key)
			return
		}
		value = objectOfProperties(merged)
	}
	o.objects[key] = value
}

// drop declares key and makes it give no object.
func (o *valueOverlay) drop(key string, nameNode *sitter.Node) {
	o.declare(key, nameNode)
	o.saturated[key] = true
	delete(o.objects, key)
}

// mergeProperties returns the properties of a and the properties of b, in
// a new slice. A property of both has the values and the properties of
// both. It reports that a property has more than maxLocalValues values.
func mergeProperties(a, b []CallArgument) ([]CallArgument, bool) {
	merged := slices.Clone(a)
	for _, property := range b {
		i := slices.IndexFunc(merged, func(p CallArgument) bool { return p.Name == property.Name })
		switch {
		case i >= 0:
			merged[i].Values = mergeValues(merged[i].Values, property.Values)
			if len(merged[i].Values) > maxLocalValues {
				return nil, true
			}
			if property.Properties != nil {
				properties, saturated := mergeProperties(merged[i].Properties, property.Properties)
				if saturated {
					return nil, true
				}
				merged[i].Properties = properties
			}
		default:
			merged = append(merged, property)
		}
	}
	return merged, false
}

func mergeValues(a, b []ArgumentValue) []ArgumentValue {
	merged := slices.Clone(a)
	for _, value := range b {
		if !slices.Contains(merged, value) {
			merged = append(merged, value)
		}
	}
	return merged
}

// roomForObject reports that the overlay can hold the object of key. Past
// maxOverlayObjects it marks the objects full.
func (o *valueOverlay) roomForObject(key string, nameNode *sitter.Node) bool {
	if o.objectsFull {
		return false
	}
	if _, exists := o.objects[key]; !exists && len(o.objects) >= maxOverlayObjects {
		o.objectsFull = true
		o.truncate(key, nameNode)
		return false
	}
	if o.objects == nil {
		o.objects = make(map[string]*object)
	}
	return true
}

// objectOf returns the object that the nearest local name of the scope
// chain holds. A declared name that holds no object, as a parameter, hides
// an object of an outer scope.
func (o *valueOverlay) objectOf(name string, scope scopeID) *object {
	if o == nil || o.objectsFull {
		return nil
	}
	node, ok := o.local(name, scope)
	if !ok {
		return nil
	}
	return o.objects[node.Namespace]
}

// declareParameters declares the receiver, the parameters and the named
// results of a function in the scope of its body.
func (cg *CallGraph) declareParameters(function *sitter.Node, treeData []byte, currentNamespace string, scope scopeID) {
	if !cg.profile.overlayScopes {
		return
	}
	for _, field := range []string{"receiver", "parameters", "parameter", "result"} {
		for _, name := range declaredNames(function.ChildByFieldName(field)) {
			cg.declareLocal(name, treeData, currentNamespace, scope)
		}
	}
}

// declareLocal declares a local name with no value in scope, when an outer
// scope or an import of the same name can give a wrong value through it.
// Any other local name takes no room in the overlay: the scope chain finds
// nothing for it either way.
//
// In a language whose names bind in the assignment graph, a name of the
// graph that another scope writes is an outer name too: the declaration
// records the binding that it hides, so the name gives no value of it.
func (cg *CallGraph) declareLocal(name *sitter.Node, treeData []byte, currentNamespace string, scope scopeID) {
	cg.declareName(name, treeData, currentNamespace, scope, true)
}

// declareWritten declares a name that a declaration with a value writes.
// An import binds its names at the root of the assignment graph, as UP for
// const { UP } = require("./util"), so such a declaration hides no root
// binding: it is the binding.
func (cg *CallGraph) declareWritten(name *sitter.Node, treeData []byte, currentNamespace string, scope scopeID) {
	cg.declareName(name, treeData, currentNamespace, scope, false)
}

func (cg *CallGraph) declareName(name *sitter.Node, treeData []byte, currentNamespace string, scope scopeID, hidesRoot bool) {
	if scope == noScope {
		return
	}
	text := name.Content(treeData)
	hidden := ""
	if !cg.profile.localValues {
		if binding, ok := searchSymbolInScopeChain(text, currentNamespace, cg); ok && !cg.locals.written[scopedBinding{binding.Namespace, scope}] && (hidesRoot || binding.Namespace != text) {
			hidden = binding.Namespace
		}
	}
	if _, outer := cg.locals.local(text, scope); outer || hidden != "" || cg.profile.localValues && cg.importName(text, currentNamespace) {
		key := cg.locals.key(scope, text)
		cg.locals.declare(key, name)
		if hidden != "" {
			cg.locals.hides[key] = hidden
		}
	}
}

// outer returns the name of an outer scope that key hides.
func (o *valueOverlay) outer(key string, nameNode *sitter.Node, treeData []byte, scope scopeID) (*assignmentNode, bool) {
	if scope == noScope || scope == fileScope {
		return nil, false
	}
	outer, ok := o.local(nameNode.Content(treeData), o.scopes[scope].parent)
	return outer, ok && outer.Namespace != key
}

// keepOuter adds the outer name that key hides to the values of key. A
// declaration of a nested block hides the outer name for some uses only,
// as block scope is not modelled.
func (o *valueOverlay) keepOuter(key string, nameNode *sitter.Node, outer *assignmentNode) {
	if o.saturated[outer.Namespace] {
		o.saturated[key] = true
		return
	}
	o.bind(key, nameNode, outer)
}

// unknownLocal makes a local name of the overlay give no value, as n after
// n *= 2, n++ or fill(&n).
func (cg *CallGraph) unknownLocal(name *sitter.Node, treeData []byte, scope scopeID) {
	o := cg.locals
	if o == nil || name == nil || name.Type() != "identifier" {
		return
	}
	if node, ok := o.local(name.Content(treeData), scope); ok {
		o.saturated[node.Namespace] = true
	}
}

// maxPatternDepth bounds the walk of a pattern of names.
const maxPatternDepth = 8

// declaredNames returns the names that a parameter list, a parameter or a
// pattern declares, in Go, JavaScript, TypeScript and Python, and the
// untyped lambda parameters of Java: through a type, a default value, a
// rest mark and a destructuring, as o in o: T, o = {}, ...o, { o } or [o].
// A default value and a type declare nothing.
func declaredNames(node *sitter.Node) []*sitter.Node {
	var names []*sitter.Node
	var walk func(node *sitter.Node, depth int)
	walk = func(node *sitter.Node, depth int) {
		if node == nil || depth > maxPatternDepth {
			return
		}
		switch node.Type() {
		case "identifier", "shorthand_property_identifier_pattern":
			names = append(names, node)
		case "parameter_declaration", "variadic_parameter_declaration":
			for i := range int(node.ChildCount()) {
				if node.FieldNameForChild(i) == "name" {
					walk(node.Child(i), depth+1)
				}
			}
		case "required_parameter", "optional_parameter":
			walk(node.ChildByFieldName("pattern"), depth+1)
		case "assignment_pattern", "object_assignment_pattern":
			walk(node.ChildByFieldName("left"), depth+1)
		case "pair_pattern":
			walk(node.ChildByFieldName("value"), depth+1)
		case "default_parameter", "typed_default_parameter":
			walk(node.ChildByFieldName("name"), depth+1)
		case "typed_parameter", "rest_pattern", "list_splat_pattern", "dictionary_splat_pattern":
			walk(node.NamedChild(0), depth+1)
		// A tuple and a list are the target of a Python with ... as (a, b).
		case "parameter_list", "formal_parameters", "parameters", "lambda_parameters", "inferred_parameters", "object_pattern", "array_pattern",
			"tuple_pattern", "list_pattern", "pattern_list", "as_pattern_target", "tuple", "list":
			for _, child := range ts.NamedChildren(node) {
				walk(child, depth+1)
			}
		}
	}
	walk(node, 0)
	return names
}
