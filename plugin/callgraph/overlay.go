package callgraph

import sitter "github.com/smacker/go-tree-sitter"

// maxOverlayNodes limits the nodes of the overlay of one file.
const maxOverlayNodes = 20000

// valueOverlay holds the values that the local names of a file bind, as
// 2048 for bits in bits := 2048. Only the values of arguments read it. A
// binding in the main assignment graph would change the callee of a call
// on the name, as client//Do for client.Do(), and plugin/indexer relies on
// that callee.
//
// Block scope is not modelled. A name of an inner block shares the key of
// its function, and a name with two writes has two values.
type valueOverlay struct {
	graph *assignmentGraph
}

// overlay returns the overlay of the graph, and makes it on the first use.
func (cg *CallGraph) overlay() *valueOverlay {
	if cg.locals == nil {
		graph := newAssignmentGraph(&cg.truncations, cg.profile.literals)
		graph.limit, graph.limitKind = maxOverlayNodes, TruncationLocalValues
		cg.locals = &valueOverlay{graph: graph}
	}
	return cg.locals
}

// declare adds a local name with no value.
func (o *valueOverlay) declare(key string, nameNode *sitter.Node) {
	o.graph.addNode(key, nameNode)
}

// bind adds value to the values of key.
func (o *valueOverlay) bind(key string, nameNode *sitter.Node, value *assignmentNode) {
	if o.graph.addNode(key, nameNode) == nil {
		return
	}
	target := o.graph.addNode(value.Namespace, nil)
	if target == nil {
		return
	}
	if !target.known() {
		target.syntax = value.syntax
	}
	o.graph.addAssignment(key, nil, value.Namespace, nil)
}

// lookup finds a local name in the scope chain of currentNamespace.
func (o *valueOverlay) lookup(name, currentNamespace string) (*assignmentNode, bool) {
	if o == nil {
		return nil, false
	}
	return o.graph.lookup(name, currentNamespace)
}

// valuesOf returns the values of an expression that is a local name with
// at least one value. It reports false for any other expression.
func (o *valueOverlay) valuesOf(expression *sitter.Node, treeData []byte, currentNamespace string) ([]*assignmentNode, bool) {
	if o == nil || expression == nil || expression.Type() != "identifier" {
		return nil, false
	}
	node, ok := o.lookup(expression.Content(treeData), currentNamespace)
	if !ok || len(node.AssignedTo) == 0 {
		return nil, false
	}
	return o.graph.resolve(node.Namespace), true
}

// hidesImport reports that the overlay binds name in the scope chain and
// that the assignment graph resolves it to an import, as rand in
// func f(rand io.Reader) when the file imports crypto/rand.
func (cg *CallGraph) hidesImport(name, currentNamespace string) bool {
	if _, local := cg.locals.lookup(name, currentNamespace); !local {
		return false
	}
	binding, ok := searchSymbolInScopeChain(name, currentNamespace, cg)
	return ok && cg.imported(binding.Namespace)
}
