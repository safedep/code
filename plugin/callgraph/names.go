package callgraph

import (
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
}

func (cg *CallGraph) nameWrites() *nameWrites {
	if cg.writes == nil {
		cg.writes = &nameWrites{unknown: make(map[string]bool), nested: make(map[string]bool)}
	}
	return cg.writes
}

// recordWrite notes a write of a name of the assignment graph: the overlay
// scope that writes it, and a value that the file cannot know, as the
// result of a function of the file or a computed value.
func (cg *CallGraph) recordWrite(namespace string, scope scopeID, value *sitter.Node, result processorResult, treeData []byte) {
	if o := cg.locals; o != nil {
		o.written[scopedBinding{namespace, scope}] = true
	}
	if value == nil || result.object != nil {
		return
	}
	if _, computed := cg.computedValues(cg.unwrap(value), treeData); computed || len(result.ImmediateAssignments) == 0 {
		cg.nameWrites().unknown[namespace] = true
	}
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
	callGraph.unknownName(callGraph.unwrap(target), treeData, currentNamespace)
	return emptyProcessor(node, treeData, currentNamespace, callGraph, metadata)
}

// unknownName makes a name of the assignment graph give no value.
func (cg *CallGraph) unknownName(name *sitter.Node, treeData []byte, currentNamespace string) {
	if name == nil || name.Type() != "identifier" {
		return
	}
	if binding, ok := searchSymbolInScopeChain(name.Content(treeData), currentNamespace, cg); ok {
		cg.nameWrites().unknown[binding.Namespace] = true
	}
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
	if cg.writes == nil || !cg.writes.nested[binding.Namespace] {
		return nil, false
	}
	values := cg.assignmentGraph.resolve(binding.Namespace)
	declaring := strings.TrimSuffix(binding.Namespace, namespaceSeparator+name)
	end := strings.LastIndex(declaring, namespaceSeparator)
	if end < 0 {
		return values, true
	}
	outer, ok := searchSymbolInScopeChain(name, declaring[:end], cg)
	if !ok || cg.writes.unknown[outer.Namespace] {
		return values, true
	}
	all := append([]*assignmentNode{}, values...)
	for _, value := range cg.assignmentGraph.resolve(outer.Namespace) {
		if !containsNode(all, value) {
			all = append(all, value)
		}
	}
	return all, true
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
