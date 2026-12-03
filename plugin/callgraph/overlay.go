package callgraph

import (
	"slices"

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

	// maxArgumentProperties and maxPropertyDepth limit the properties of
	// one object and their nesting. maxArgumentValues limits the values of
	// one argument or property, in every language: an argument with more
	// values gives none. It is higher than maxLocalValues, because the
	// operands of an expression add their values. These are limits of the
	// model, not of the resources: the build drops the rest with no
	// record, so a dropped value reads as missing, never as wrong.
	maxArgumentProperties = 64
	maxPropertyDepth      = 3
	maxArgumentValues     = 32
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

	// saturated holds the keys of the names and the objects past
	// maxLocalValues. They give no value.
	saturated map[string]bool

	// namesFull and objectsFull mark an overlay past maxOverlayNodes or
	// maxOverlayObjects. A declaration past the limit is lost, so the
	// overlay can no longer tell a local name from an outer one, and it
	// gives nothing more.
	namesFull, objectsFull bool
}

// overlay returns the overlay of the graph, and makes it on the first use.
func (cg *CallGraph) overlay() *valueOverlay {
	if cg.locals == nil {
		graph := newAssignmentGraph(&cg.truncations, cg.profile.literals)
		graph.limit, graph.limitKind = maxOverlayNodes, TruncationLocalValues
		cg.locals = &valueOverlay{graph: graph, saturated: make(map[string]bool)}
	}
	return cg.locals
}

// truncate records TruncationLocalValues at the name.
func (o *valueOverlay) truncate(key string, nameNode *sitter.Node) {
	o.graph.truncations.add(TruncationLocalValues, key, nameNode)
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

// local finds a local name in the scope chain of currentNamespace.
func (o *valueOverlay) local(name, currentNamespace string) (*assignmentNode, bool) {
	if o == nil || o.namesFull {
		return nil, false
	}
	return o.graph.lookup(name, currentNamespace)
}

// localValues returns the values of an expression that is a local name of
// the overlay: the values of the overlay, or no value for a name with no
// value that hides an import. It reports false for any other expression,
// which keeps the values of the assignment graph.
func (cg *CallGraph) localValues(expression *sitter.Node, treeData []byte, currentNamespace string) ([]*assignmentNode, bool) {
	o := cg.locals
	if o == nil || expression == nil || expression.Type() != "identifier" {
		return nil, false
	}
	name := expression.Content(treeData)
	if cg.hidesImport(name, currentNamespace) {
		if node, ok := o.local(name, currentNamespace); ok && len(node.AssignedTo) > 0 && !o.saturated[node.Namespace] {
			return o.graph.resolve(node.Namespace), true
		}
		return []*assignmentNode{}, true
	}
	node, ok := o.local(name, currentNamespace)
	if !ok || len(node.AssignedTo) == 0 || o.saturated[node.Namespace] {
		return nil, false
	}
	return o.graph.resolve(node.Namespace), true
}

// hidesImport reports that name may be a local name that hides an import
// of the same name, as rand in func f(rand io.Reader) when the file
// imports crypto/rand: the overlay binds it in the scope chain, or the
// overlay is full and cannot tell.
func (cg *CallGraph) hidesImport(name, currentNamespace string) bool {
	o := cg.locals
	if o == nil {
		return false
	}
	if !o.namesFull {
		if _, local := o.graph.lookup(name, currentNamespace); !local {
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
func (o *valueOverlay) record(key string, nameNode *sitter.Node, properties []CallArgument) {
	if o.saturated[key] || !o.roomForObject(key, nameNode) {
		return
	}
	if existing, exists := o.objects[key]; exists {
		merged, saturated := mergeProperties(existing, properties)
		if saturated {
			o.saturated[key] = true
			o.objects[key] = nil
			return
		}
		properties = merged
	}
	o.objects[key] = properties
}

// mergeProperties returns the properties of a and the properties of b, in
// a new slice. A property of both has the values and the properties of
// both. The result keeps at most maxArgumentProperties. It reports that a
// property has more than maxLocalValues values.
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
		case len(merged) < maxArgumentProperties:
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

// hide records that key holds no object, so that it hides an object of an
// outer scope.
func (o *valueOverlay) hide(key string, nameNode *sitter.Node) {
	if o.roomForObject(key, nameNode) {
		o.objects[key] = nil
	}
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
		o.objects = make(map[string][]CallArgument)
	}
	return true
}

// propertiesOf returns the properties of the object that a local name
// holds, through the scope chain.
func (o *valueOverlay) propertiesOf(name, currentNamespace string) []CallArgument {
	if o == nil || o.objectsFull {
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
func hideOuterObjects(function *sitter.Node, treeData []byte, namespace string, callGraph *CallGraph) {
	o := callGraph.locals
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
