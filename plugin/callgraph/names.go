package callgraph

import (
	"slices"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

// nameWrites holds what the writes of a file tell about the names of the
// assignment graph, by the namespace of the binding, as a.js//f//n. Only
// the values of arguments and properties read it, so the edges do not
// change. Go keeps the same facts in its overlay.
type nameWrites struct {
	// unknown holds the names that a write of a value that the file cannot
	// know sets, as n = pick(), n *= 2 or n++. Write order is not
	// modelled, so such a name gives no value for every use.
	unknown map[string]bool

	// nested holds the names that a declaration of a nested block binds,
	// as let bits = 512 in { ... }. Block scope is not modelled, so such a
	// name gives the values of the outer name that it hides too.
	nested map[string]bool

	// joined holds the values that a function writes to a name of an outer
	// namespace or to a field, as 512 for bits after
	// function never() { bits = 512 }. The assignment graph keeps such a
	// write in the namespace of the function, so the name joins them.
	joined map[string][]*assignmentNode
}

func (cg *CallGraph) nameWrites() *nameWrites {
	if cg.writes == nil {
		cg.writes = &nameWrites{unknown: make(map[string]bool), nested: make(map[string]bool), joined: make(map[string][]*assignmentNode)}
	}
	return cg.writes
}

// recordWrite notes a write of a name of the assignment graph: the overlay
// scope that writes it, and a value that the file cannot know.
func (cg *CallGraph) recordWrite(namespace string, scope scopeID, value *sitter.Node, result processorResult, treeData []byte, currentNamespace string) {
	if o := cg.locals; o != nil {
		o.written[scopedBinding{namespace, scope}] = true
	}
	if value == nil || result.object != nil {
		return
	}
	if cg.unknownValue(value, result, treeData, currentNamespace, scope) {
		cg.nameWrites().unknown[namespace] = true
	}
}

// unknownValue reports that a written value is one that the file cannot
// know: the result of a function of the file, a computed value, or a choice
// that gives no value, as flag ? bits : 2048 after bits /= 4. The choice
// reads the writes that come before it, as an argument does.
func (cg *CallGraph) unknownValue(value *sitter.Node, result processorResult, treeData []byte, currentNamespace string, scope scopeID) bool {
	if _, computed := cg.computedValues(cg.unwrap(value), treeData); computed || len(result.ImmediateAssignments) == 0 {
		return true
	}
	return result.operands != nil && len(cg.valuesOf(value, result, treeData, currentNamespace, scope)) == 0
}

// compoundWriteProcessor makes the name that a compound assignment or an
// increment writes give no value, as n in n *= 2 or n++. It processes the
// children as emptyProcessor does.
func compoundWriteProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	target := node.ChildByFieldName("left")
	if target == nil {
		target = node.ChildByFieldName("argument")
	}
	if target == nil && node.NamedChildCount() > 0 {
		target = node.NamedChild(0)
	}
	target = callGraph.unwrap(target)
	if _, member := callGraph.profile.members[target.Type()]; member && callGraph.locals != nil && metadata.scope != noScope {
		callGraph.dropObjectOf(target, treeData, metadata.scope)
	}
	callGraph.unknownName(target, treeData, currentNamespace, metadata.scope)
	return emptyProcessor(node, treeData, currentNamespace, callGraph, metadata)
}

// unknownName makes a name of the assignment graph give no value.
// A parameter or a local that hides the binding takes the write, so the
// binding keeps its values.
func (cg *CallGraph) unknownName(name *sitter.Node, treeData []byte, currentNamespace string, scope scopeID) {
	if name == nil || name.Type() != "identifier" {
		return
	}
	text := name.Content(treeData)
	if binding, ok := searchSymbolInScopeChain(text, currentNamespace, cg); ok && !cg.hidden(text, binding, currentNamespace, scope) {
		cg.nameWrites().unknown[binding.Namespace] = true
	}
}

// unknownLocalWrite makes a name of the current namespace give no value,
// as w after for (w of list) or k after k, j = load(). A name of an outer
// namespace keeps its values: the write declares a name of its own there.
//
// The write also drops the object that the overlay records for the name,
// as for opts after [opts] = options.
func (cg *CallGraph) unknownLocalWrite(name *sitter.Node, treeData []byte, currentNamespace string, scope scopeID) {
	if name == nil || name.Type() != "identifier" {
		return
	}
	text := name.Content(treeData)
	if o := cg.locals; o != nil && scope != noScope {
		if node, ok := o.local(text, scope); ok && o.objects[node.Namespace] != nil {
			o.drop(node.Namespace, name)
		}
	}
	if binding, ok := searchSymbolInScopeChain(text, currentNamespace, cg); ok && binding.Namespace == currentNamespace+namespaceSeparator+text {
		cg.nameWrites().unknown[binding.Namespace] = true
	}
}

// outerBinding returns the binding of an outer namespace that a write in
// a function sets, as bits for function never() { bits = 512 } or the
// field keySize for void weaken() { keySize = 512; }. It runs before the
// write, while the function has no binding of its own for the name. In
// Python an assignment declares a local name, so it writes no outer name.
//
// A bare name that a parameter or a local of the function declares, as
// bits in function set(bits) { bits = 512 }, writes that name, not the
// outer one. A field of this, as this.keySize, is the field.
func (cg *CallGraph) outerBinding(name *sitter.Node, bare bool, treeData []byte, currentNamespace string, scope scopeID) string {
	if name == nil || cg.profile.assignmentDeclares || cg.profile.localValues {
		return ""
	}
	text := name.Content(treeData)
	binding, ok := searchSymbolInScopeChain(text, currentNamespace, cg)
	if !ok || binding.Namespace == text || binding.Namespace == currentNamespace+namespaceSeparator+text {
		return ""
	}
	if bare && cg.hidden(text, binding, currentNamespace, scope) {
		return ""
	}
	return binding.Namespace
}

// joinWrite adds the values of a write in a function to the outer binding
// that it sets. A value that the file cannot know makes the binding give
// no value.
func (cg *CallGraph) joinWrite(binding string, value *sitter.Node, result processorResult, treeData []byte, currentNamespace string, scope scopeID) {
	w := cg.nameWrites()
	if cg.unknownValue(value, result, treeData, currentNamespace, scope) {
		w.unknown[binding] = true
		return
	}
	for _, node := range result.ImmediateAssignments {
		w.joined[binding] = union(w.joined[binding], cg.assignmentGraph.terminals(node))
	}
}

// writtenName returns the name that an assignment writes: a name, or a
// field of this, as alg for this.alg = a. It is nil for any other target.
func (cg *CallGraph) writtenName(target *sitter.Node, treeData []byte) *sitter.Node {
	var object, field *sitter.Node
	switch target.Type() {
	case "identifier":
		return target
	case "field_access":
		object, field = target.ChildByFieldName("object"), target.ChildByFieldName("field")
	default:
		shape, ok := cg.profile.members[target.Type()]
		if !ok || shape.index {
			return nil
		}
		object, field = shape.object.of(target), shape.name.of(target)
	}
	if object == nil || field == nil || object.Content(treeData) != cg.profile.instanceKeyword {
		return nil
	}
	return field
}

// boundValues returns the values of a name of the assignment graph with
// what the declarations and the writes of the file tell: no value for a
// name that a declaration of an inner scope hides, as a parameter or a
// loop variable of the same name, or that a write of unknown value sets,
// and the values of the outer name too for a name that a nested block
// declares. It reports false for any other expression, and for a language
// whose overlay gives the values of local names.
func (cg *CallGraph) boundValues(expression *sitter.Node, treeData []byte, currentNamespace string, scope scopeID) ([]*assignmentNode, bool) {
	if expression == nil || cg.profile.localValues || expression.Type() != "identifier" {
		return nil, false
	}
	return cg.nameValues(expression.Content(treeData), currentNamespace, scope)
}

func (cg *CallGraph) nameValues(name, currentNamespace string, scope scopeID) ([]*assignmentNode, bool) {
	binding, ok := searchSymbolInScopeChain(name, currentNamespace, cg)
	if !ok {
		return nil, false
	}
	if cg.hidden(name, binding, currentNamespace, scope) || cg.writes != nil && cg.writes.unknown[binding.Namespace] {
		return []*assignmentNode{}, true
	}
	if cg.writes == nil || !cg.writes.nested[binding.Namespace] && cg.writes.joined[binding.Namespace] == nil {
		return nil, false
	}
	values := union(cg.assignmentGraph.resolve(binding.Namespace), cg.writes.joined[binding.Namespace])
	if !cg.writes.nested[binding.Namespace] {
		return values, true
	}
	declaring := strings.TrimSuffix(binding.Namespace, namespaceSeparator+name)
	end := strings.LastIndex(declaring, namespaceSeparator)
	if end < 0 {
		return values, true
	}
	outer, ok := searchSymbolInScopeChain(name, declaring[:end], cg)
	if !ok || cg.writes.unknown[outer.Namespace] {
		return values, true
	}
	return union(values, union(cg.assignmentGraph.resolve(outer.Namespace), cg.writes.joined[outer.Namespace])), true
}

// union returns the nodes of a and the nodes of b that a does not hold, in
// a new slice when b adds one.
func union(a, b []*assignmentNode) []*assignmentNode {
	out := a
	for _, node := range b {
		if !containsNode(out, node) {
			out = append(slices.Clip(out), node)
		}
	}
	return out
}

func containsNode(nodes []*assignmentNode, node *assignmentNode) bool {
	for _, n := range nodes {
		if n.Namespace == node.Namespace {
			return true
		}
	}
	return false
}

// hidden reports that a declaration of an inner scope hides the binding
// that the scope chain of the assignment graph finds for name: a name
// that the overlay declares in the scope chain with that binding as the
// one it hides, or, in Java, a declared name of an inner namespace.
func (cg *CallGraph) hidden(name string, binding *assignmentNode, currentNamespace string, scope scopeID) bool {
	if o := cg.locals; o != nil {
		if node, ok := o.local(name, scope); ok && o.hides[node.Namespace] == binding.Namespace {
			declaring, _ := o.scopeOf(node.Namespace)
			return !o.written[scopedBinding{binding.Namespace, declaring}]
		}
	}
	t := cg.types
	if t == nil || t.full || !t.names[name] {
		return false
	}
	_, declared, ok := nearest(t.entries, name, currentNamespace, func(*declaredType) bool { return true })
	if !ok {
		return false
	}
	bindingScope := ""
	if binding.Namespace != name {
		bindingScope = strings.TrimSuffix(binding.Namespace, namespaceSeparator+name)
	}
	return declared != bindingScope && (bindingScope == "" || strings.HasPrefix(declared, bindingScope+namespaceSeparator))
}

// hidesOuterBinding reports that the assignment graph binds name in a
// namespace around currentNamespace.
func (cg *CallGraph) hidesOuterBinding(name, currentNamespace string) bool {
	end := strings.LastIndex(currentNamespace, namespaceSeparator)
	if end < 0 {
		return false
	}
	_, ok := searchSymbolInScopeChain(name, currentNamespace[:end], cg)
	return ok
}

// nestedDeclaration reports that a declaration statement sits in a nested
// block of its function, as let bits = 512 in { ... } or a variable of a
// for loop, and not in the body of a function or at the top of the file or
// of a class.
func nestedDeclaration(statement *sitter.Node) bool {
	container := statement.Parent()
	for container != nil && container.Type() == "export_statement" {
		container = container.Parent()
	}
	if container == nil {
		return false
	}
	switch container.Type() {
	case "program", "class_body", "source_file", "module":
		return false
	}
	function := container.Parent()
	return function == nil || function.ChildByFieldName("parameters") == nil && function.ChildByFieldName("parameter") == nil
}
