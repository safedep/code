package callgraph

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/safedep/code/pkg/ts"
	sitter "github.com/smacker/go-tree-sitter"
)

// object holds the properties of an object literal or a dictionary, their
// count over all levels and their depth. It does not change once a
// processor gives it, so calls and records share it.
type object struct {
	properties []CallArgument
	count      int
	depth      int

	// nested is the object one level less deep, made on the first use, so
	// that an object can sit under a property within maxPropertyDepth.
	nested *object

	// index maps the name of a property to its place once the object has
	// indexedProperties of them, so that a spread of a large object does
	// not compare each pair of names.
	index map[string]int
}

const indexedProperties = 16

// place returns the place of the property with the name, or -1.
func (o *object) place(name string) int {
	if o.index != nil {
		if i, found := o.index[name]; found {
			return i
		}
		return -1
	}
	return slices.IndexFunc(o.properties, func(p CallArgument) bool { return p.Name == name })
}

func newObject() *object {
	return &object{properties: []CallArgument{}}
}

// objectOfProperties makes the object of properties within the limits of
// the model.
func objectOfProperties(properties []CallArgument) *object {
	o := newObject()
	for _, property := range properties {
		o.set(property)
	}
	return o
}

// set adds a property whose properties are within maxPropertyDepth-1
// levels, as the properties of an object of at most maxPropertyDepth. A
// property of the same name is replaced in place, as the last duplicate
// key wins in JavaScript and Python. A property that does not fit in
// maxObjectProperties keeps no properties of its own, or is dropped.
func (o *object) set(property CallArgument) {
	i := o.place(property.Name)
	count := o.count
	if i >= 0 {
		count -= 1 + countOf(o.properties[i].Properties)
	}
	cost := 1 + countOf(property.Properties)
	if count+cost > maxObjectProperties {
		property.Properties, cost = nil, 1
		if count+cost > maxObjectProperties {
			return
		}
	}
	if i >= 0 {
		o.properties[i] = property
	} else {
		o.properties = append(o.properties, property)
		switch {
		case o.index != nil:
			o.index[property.Name] = len(o.properties) - 1
		case len(o.properties) == indexedProperties:
			o.index = make(map[string]int, 2*indexedProperties)
			for j, p := range o.properties {
				o.index[p.Name] = j
			}
		}
	}
	o.count = count + cost
	o.depth = max(o.depth, 1+depthOf(property.Properties))
}

// shallow returns the object within maxPropertyDepth-1 levels.
func (o *object) shallow() *object {
	if o.depth < maxPropertyDepth {
		return o
	}
	if o.nested == nil {
		o.nested = objectOfProperties(withinDepth(o.properties, maxPropertyDepth-1))
	}
	return o.nested
}

func countOf(properties []CallArgument) int {
	count := len(properties)
	for _, property := range properties {
		count += countOf(property.Properties)
	}
	return count
}

func depthOf(properties []CallArgument) int {
	if len(properties) == 0 {
		return 0
	}
	depth := 0
	for _, property := range properties {
		depth = max(depth, depthOf(property.Properties))
	}
	return depth + 1
}

// withinDepth returns a copy of the properties with at most levels of
// nesting.
func withinDepth(properties []CallArgument, levels int) []CallArgument {
	if levels <= 0 || properties == nil {
		return nil
	}
	trimmed := make([]CallArgument, len(properties))
	for i, property := range properties {
		property.Properties = withinDepth(property.Properties, levels-1)
		trimmed[i] = property
	}
	return trimmed
}

// objectLiteralProcessor processes each member of an object literal or a
// dictionary one time, as skipResultsProcessor does, and gives the object.
// A pair with a plain key gives a property with the values of its value. A
// shorthand reads the name, and a spread of a local name copies the
// properties that the name holds. A spread of an unknown object and a key
// that it cannot name, as a computed key, drop the properties before them.
// A later key replaces an earlier one. The object
// gives no value, so the edges do not change.
//
// Known gaps, each one a missing property: a computed key, a key with an
// escape, a method, a spread of an object literal, dict(alg=...) in
// Python, a comprehension, an object in a ternary, in opts || {} or in an
// array, the first name of y = z = {}, a walrus or a tuple assignment of
// an object, <any>{} of TypeScript, and a use before the declaration. A
// call that changes an object, as Object.assign(o, ...), o.update(...) or
// mutate(o), delete o.x, and a write to a member of an alias, as o4.x = 1
// after o4 = o3, leave the properties stale.
func objectLiteralProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	result := newProcessorResult()
	if node == nil {
		return result
	}
	shape := callGraph.profile.objects[node.Type()]
	scope := metadata.scope
	o := newObject()

	processChildrenWith(node, treeData, currentNamespace, callGraph, metadata, func(member *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
		switch member.Type() {
		case shape.pair:
			value := shape.value.of(member)
			var valueResult processorResult
			memberResult := processChildrenWith(member, treeData, currentNamespace, callGraph, metadata, func(part *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
				partResult := processNode(part, treeData, currentNamespace, callGraph, metadata)
				if value != nil && part.Equal(value) {
					valueResult = partResult
				}
				return partResult
			})
			name, ok := callGraph.profile.propertyName(shape, shape.key.of(member), treeData)
			switch {
			case !ok:
				// A key that the processor cannot name, as a computed key,
				// can replace each property before it, so they are dropped.
				o = newObject()
			case value != nil:
				property := callGraph.assignmentGraph.argumentOf(callGraph.valuesOf(value, valueResult, treeData, currentNamespace, scope))
				property.Name = name
				property.Properties = nestedProperties(callGraph.objectOf(value, valueResult, treeData, scope))
				o.set(property)
			}
			return memberResult
		case shape.shorthand:
			o.set(callGraph.shorthandProperty(member, treeData, currentNamespace, scope))
		case shape.spread:
			var spreadObject *object
			if spread := callGraph.unwrap(member.NamedChild(0)); spread != nil && spread.Type() == "identifier" {
				spreadObject = callGraph.locals.objectOf(spread.Content(treeData), scope)
			}
			// A spread of an unknown object can replace each property
			// before it, so they are dropped.
			if spreadObject == nil {
				o = newObject()
			}
			if spreadObject != nil {
				for _, property := range spreadObject.properties {
					o.set(property)
				}
			}
		}
		return processNode(member, treeData, currentNamespace, callGraph, metadata)
	})

	result.object = o
	return result
}

// nestedProperties returns the properties of an object that a property
// holds, one level less deep, or nil for no object.
func nestedProperties(o *object) []CallArgument {
	if o == nil {
		return nil
	}
	return o.shallow().properties
}

// shorthandProperty makes the property of a shorthand, as modulusLength in
// { modulusLength }, from the binding of the name. A name with no binding
// gives a property with no value, and adds no node.
func (cg *CallGraph) shorthandProperty(shorthand *sitter.Node, treeData []byte, currentNamespace string, scope scopeID) CallArgument {
	name := shorthand.Content(treeData)
	property := CallArgument{Name: name, Values: []ArgumentValue{}}
	if values, ok := cg.nameValues(name, currentNamespace, scope); ok {
		property.Values = cg.assignmentGraph.argumentOf(values).Values
	} else if binding, ok := searchSymbolInScopeChain(name, currentNamespace, cg); ok {
		property.Values = cg.assignmentGraph.argumentOf(cg.assignmentGraph.resolve(binding.Namespace)).Values
	}
	property.Properties = nestedProperties(cg.locals.objectOf(name, scope))
	return property
}

// objectOf returns the object of an expression and the result of its
// processor: an object literal, or the object that a local name holds.
func (cg *CallGraph) objectOf(expression *sitter.Node, result processorResult, treeData []byte, scope scopeID) *object {
	if result.object != nil {
		return result.object
	}
	if expression = cg.unwrap(expression); expression != nil && expression.Type() == "identifier" {
		return cg.locals.objectOf(expression.Content(treeData), scope)
	}
	return nil
}

// attach returns the properties of an object for an argument. The
// arguments of one file hold at most maxAttachedProperties properties.
// Past the budget an argument gets none, and the build records
// TruncationLocalValues.
func (cg *CallGraph) attach(o *object, argument *sitter.Node, currentNamespace string) []CallArgument {
	if o == nil {
		return nil
	}
	if cg.attachedProperties+o.count > maxAttachedProperties {
		cg.truncate(TruncationLocalValues, currentNamespace, argument)
		return nil
	}
	cg.attachedProperties += o.count
	return o.properties
}

// declarationMode tells how a declaration or an assignment writes a name.
type declarationMode int

const (
	// assigns writes the key of the name that the scope chain holds, as
	// cfg = {} in JavaScript, which can write a let of an outer function.
	assigns declarationMode = iota
	// declaresLocal writes the key of the current scope, as an assignment
	// of Python. A second write merges.
	declaresLocal
	// declaresBlock is a const of JavaScript, and declaresRebindable a let
	// or a var. A let or a var always declares its name, so that a callback
	// can write it. A second declaration of a name in one function scope
	// is a declaration of another block: the name gives no object.
	declaresBlock
	declaresRebindable
)

// declarationModeOf returns the mode of a variable declarator.
func declarationModeOf(declarator *sitter.Node) declarationMode {
	parent := declarator.Parent()
	switch {
	case parent == nil:
		return declaresBlock
	case parent.Type() == "variable_declaration", hasToken(parent, "let"):
		return declaresRebindable
	}
	return declaresBlock
}

// recordProperties records the object of the value of a declaration or an
// assignment under the name, so that an argument that is the name reads
// it. Each other name of the left side, as in a destructuring or a tuple,
// is declared, so that it hides an object of an outer scope.
func (cg *CallGraph) recordProperties(left, value *sitter.Node, result processorResult, treeData []byte, currentNamespace string, scope scopeID, mode declarationMode) {
	if left == nil || cg.locals == nil || scope == noScope {
		return
	}
	o := cg.objectOf(value, result, treeData, scope)
	if _, member := cg.profile.members[left.Type()]; member {
		cg.dropObjectOf(left, treeData, scope)
		return
	}
	if left.Type() != "identifier" {
		if mode != assigns {
			for _, name := range declaredNames(left) {
				cg.declareWritten(name, treeData, currentNamespace, scope)
			}
		}
		return
	}
	name := left.Content(treeData)
	key := cg.locals.key(scope, name)
	switch mode {
	case assigns:
		if existing, ok := cg.locals.local(name, scope); ok {
			key = existing.Namespace
		}
	case declaresBlock, declaresRebindable:
		if _, declared := cg.locals.graph.Assignments[key]; declared {
			cg.locals.drop(key, left)
			return
		}
		if mode == declaresRebindable && o == nil {
			cg.locals.declare(key, left)
			return
		}
		// Block scope is not modelled: a name of a nested block hides the
		// object of the outer name for some uses only, so it keeps it too.
		if o != nil {
			if outer := cg.locals.objectOf(name, scope); outer != nil {
				if declarator := left.Parent(); declarator != nil && nestedDeclaration(declarator.Parent()) {
					cg.locals.record(key, left, outer)
				}
			}
		}
	}
	if o == nil {
		// A write of no object makes the recorded object stale.
		if cg.locals.objects[key] != nil {
			cg.locals.drop(key, left)
			return
		}
		if mode != assigns {
			cg.declareWritten(left, treeData, currentNamespace, scope)
		}
		return
	}
	cg.locals.record(key, left, o)
}

// dropObjectOf drops the object of the name at the root of a member that
// the file writes, as o for o.modulusLength = 1024 or o["alg"] = "none".
// The model does not follow a write to a member, so the properties of the
// name would be stale.
func (cg *CallGraph) dropObjectOf(member *sitter.Node, treeData []byte, scope scopeID) {
	root := member
	for depth := 0; root != nil && depth <= maxMemberExpressionDepth; depth++ {
		shape, ok := cg.profile.members[root.Type()]
		if !ok {
			break
		}
		root = cg.unwrap(shape.object.of(root))
	}
	if root == nil || root.Type() != "identifier" {
		return
	}
	if node, ok := cg.locals.local(root.Content(treeData), scope); ok && cg.locals.objects[node.Namespace] != nil {
		cg.locals.drop(node.Namespace, root)
	}
}

// propertyName returns the name of a property key: the runtime name of a
// number, or the content of a string with no escape and no bytes prefix.
// A computed key has no name.
func (p *languageProfile) propertyName(shape objectShape, key *sitter.Node, treeData []byte) (string, bool) {
	if key == nil {
		return "", false
	}
	switch {
	case shape.keys[key.Type()]:
		return key.Content(treeData), true
	case shape.numbers[key.Type()]:
		return numberName(key.Content(treeData))
	}
	for _, part := range ts.NamedChildren(key) {
		switch {
		case p.strings.fragments[part.Type()] && part.NamedChildCount() > 0:
			return "", false
		case p.strings.quotes[part.Type()] && strings.ContainsAny(part.Content(treeData), "bB"):
			return "", false
		}
	}
	return p.memberName(key, treeData)
}

// numberName returns the name that the runtime gives a number key, as 16
// for 0x10 and 1 for 1.0.
func numberName(text string) (string, bool) {
	if n, err := strconv.ParseInt(text, 0, 64); err == nil {
		return strconv.FormatInt(n, 10), true
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(text, "_", ""), 64)
	if err != nil || math.Abs(f) >= 1e21 {
		return "", false
	}
	return strconv.FormatFloat(f, 'f', -1, 64), true
}
