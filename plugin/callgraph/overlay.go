package callgraph

import (
	"slices"

	"github.com/safedep/code/pkg/ts"
	sitter "github.com/smacker/go-tree-sitter"
)

const (
	// maxOverlayNodes and maxOverlayObjects limit the names and the objects
	// of the overlay of one file. Past them the build records
	// TruncationLocalValues.
	maxOverlayNodes   = 20000
	maxOverlayObjects = 5000

	// maxArgumentProperties and maxPropertyDepth limit the properties of
	// one object and their nesting. They are limits of the model, not of
	// the resources: the build drops the rest with no record, so a dropped
	// property reads as missing, never as wrong.
	maxArgumentProperties = 64
	maxPropertyDepth      = 3
)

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

	// objects hold the properties of the objects that the local names
	// hold, by the key of the name. A call that passes a name shares the
	// slice.
	objects map[string][]CallArgument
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

// record adds the properties of an object that key holds. A second write
// merges its properties into the first ones: a property of both writes
// has the values of both, as a name with two writes has.
func (o *valueOverlay) record(key string, nameNode *sitter.Node, properties []CallArgument) {
	existing, exists := o.objects[key]
	if !o.roomFor(key, nameNode) {
		return
	}
	if exists {
		properties = mergeProperties(existing, properties)
	}
	o.objects[key] = properties
}

// mergeProperties returns the properties of a and the properties of b, in
// a new slice. A property of both has the values and the properties of
// both. The result keeps at most maxArgumentProperties.
func mergeProperties(a, b []CallArgument) []CallArgument {
	merged := slices.Clone(a)
	for _, property := range b {
		i := slices.IndexFunc(merged, func(p CallArgument) bool { return p.Name == property.Name })
		switch {
		case i >= 0:
			merged[i].Values = mergeValues(merged[i].Values, property.Values)
			if property.Properties != nil {
				merged[i].Properties = mergeProperties(merged[i].Properties, property.Properties)
			}
		case len(merged) < maxArgumentProperties:
			merged = append(merged, property)
		}
	}
	return merged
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

// hide records that key holds no object, so that it hides an object of an
// outer scope.
func (o *valueOverlay) hide(key string, nameNode *sitter.Node) {
	if o.roomFor(key, nameNode) {
		o.objects[key] = nil
	}
}

// roomFor reports that the overlay can hold the object of key. Past
// maxOverlayObjects it records TruncationLocalValues.
func (o *valueOverlay) roomFor(key string, nameNode *sitter.Node) bool {
	if _, exists := o.objects[key]; !exists && len(o.objects) >= maxOverlayObjects {
		o.graph.truncations.add(TruncationLocalValues, key, nameNode)
		return false
	}
	if o.objects == nil {
		o.objects = make(map[string][]CallArgument)
	}
	return true
}

// propertiesOf returns the properties of the object that a local name
// holds, through the scope chain.
func (o *valueOverlay) propertiesOf(name, currentNamespace string) []CallArgument {
	if o == nil {
		return nil
	}
	properties, _ := lookupScope(o.objects, name, currentNamespace)
	return properties
}

// hideOuterObjects records no object for each parameter of a function that
// has the name of an object of an outer scope, so that an argument that is
// the parameter does not read the outer object. The assignment graph does
// not model the parameters of JavaScript and Python. A destructured
// parameter is a known uncovered case, and a function with no name runs in
// the namespace that holds it, so its parameter hides the object there.
func (cg *CallGraph) hideOuterObjects(function *sitter.Node, treeData []byte, namespace string) {
	o := cg.locals
	if o == nil || len(o.objects) == 0 {
		return
	}
	for _, field := range []string{"parameters", "parameter"} {
		list := function.ChildByFieldName(field)
		if list == nil {
			continue
		}
		parameters := []*sitter.Node{list}
		if list.Type() != "identifier" {
			parameters = ts.NamedChildren(list)
		}
		for _, parameter := range parameters {
			name := parameterName(parameter)
			if name == nil {
				continue
			}
			text := name.Content(treeData)
			if _, outer := lookupScope(o.objects, text, namespace); outer {
				o.hide(namespace+namespaceSeparator+text, name)
			}
		}
	}
}

// parameterName returns the name of a parameter, through a type, a default
// value or a rest mark, as x in x: int, x = 1 or ...x.
func parameterName(parameter *sitter.Node) *sitter.Node {
	for depth := 0; parameter != nil && depth < 3; depth++ {
		if parameter.Type() == "identifier" {
			return parameter
		}
		next := parameter.ChildByFieldName("pattern")
		if next == nil {
			next = parameter.ChildByFieldName("left")
		}
		if next == nil {
			next = parameter.ChildByFieldName("name")
		}
		if next == nil && parameter.NamedChildCount() > 0 {
			next = parameter.NamedChild(0)
		}
		parameter = next
	}
	return nil
}
