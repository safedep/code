package callgraph

import (
	"slices"
	"strings"

	"github.com/safedep/code/core"
	"github.com/safedep/code/langcode"
	"github.com/safedep/code/pkg/ts"
	"github.com/safedep/dry/log"
	sitter "github.com/smacker/go-tree-sitter"
)

// goProfile has no instance keyword. A Go method names its receiver.
var goProfile = languageProfile{
	code:               core.LanguageCodeGo,
	separators:         []string{"/"},
	rootCallsFunctions: true,
	builtins:           langcode.Builtins(langcode.Go),
	processors: map[string]nodeProcessor{
		"assignment_statement":       goBindingProcessor,
		"binary_expression":          goOperatorProcessor,
		"dec_statement":              goIncrementProcessor,
		"call_expression":            goCallExpressionProcessor,
		"composite_literal":          goCompositeLiteralProcessor,
		"const_spec":                 goBindingProcessor,
		"func_literal":               goFuncLiteralProcessor,
		"index_expression":           goOperatorProcessor,
		"inc_statement":              goIncrementProcessor,
		"function_declaration":       functionDefinitionProcessor,
		"method_declaration":         goMethodDeclarationProcessor,
		"range_clause":               goBindingProcessor,
		"receive_statement":          goBindingProcessor,
		"selector_expression":        goSelectorProcessor,
		"short_var_declaration":      goBindingProcessor,
		"slice_expression":           skipResultsProcessor,
		"type_arguments":             skippedProcessor,
		"type_conversion_expression": goTypeConversionProcessor,
		"type_identifier":            skippedProcessor,
		"type_switch_statement":      goBindingProcessor,
		"unary_expression":           goOperatorProcessor,
		"var_spec":                   goBindingProcessor,
	},
	literals: map[string]bool{
		"false":                      true,
		"float_literal":              true,
		"imaginary_literal":          true,
		"int_literal":                true,
		"interpreted_string_literal": true,
		"raw_string_literal":         true,
		"rune_literal":               true,
		"true":                       true,
	},
	ignored: map[string]bool{"comment": true, "import_declaration": true},
	reachable: map[string]bool{
		"function_declaration": true,
		"method_declaration":   true,
	},
	transparent: map[string]childPosition{"parenthesized_expression": firstChild},
	members: map[string]memberShape{
		"selector_expression": {object: named("operand"), name: named("field")},
	},
	unary:            map[string]bool{"unary_expression": true},
	binary:           map[string]bool{"binary_expression": true},
	opaque:           map[string]bool{"index_expression": true},
	argumentList:     "argument_list",
	functionLiterals: map[string]bool{"func_literal": true},
	valueRoots:       map[string]bool{"call_expression": true, "composite_literal": true, "unary_expression": true, "type_assertion_expression": true},
	bindFileValues:   goBindFileValues,
	overlayScopes:    true,
	localValues:      true,
}

// goBinding is a declaration or an assignment of local names, as
// bits := 2048, var b = 4096, const c = 512 or a = b.
type goBinding struct {
	names  []*sitter.Node
	values *sitter.Node
	// declares marks a binding that declares its names in the current
	// namespace. An assignment with = writes the names that the scope
	// chain already holds.
	declares bool
}

// goBindingOf returns the parts of a binding. An assignment with an
// operator other than =, as x += 1, binds nothing.
func goBindingOf(node *sitter.Node) (goBinding, bool) {
	switch node.Type() {
	case "short_var_declaration":
		return goBinding{names: ts.NamedChildren(node.ChildByFieldName("left")), values: node.ChildByFieldName("right"), declares: true}, true
	case "assignment_statement":
		if !hasToken(node, "=") {
			return goBinding{}, false
		}
		return goBinding{names: ts.NamedChildren(node.ChildByFieldName("left")), values: node.ChildByFieldName("right")}, true
	case "range_clause", "receive_statement":
		if !hasToken(node, ":=") {
			return goBinding{}, false
		}
		return goBinding{names: ts.NamedChildren(node.ChildByFieldName("left")), declares: true}, true
	case "type_switch_statement":
		return goBinding{names: ts.NamedChildren(node.ChildByFieldName("alias")), declares: true}, true
	case "var_spec", "const_spec":
		// The grammar gives the field name to the commas between the names
		// of a const_spec too.
		binding := goBinding{values: node.ChildByFieldName("value"), declares: true}
		for i := range int(node.ChildCount()) {
			if child := node.Child(i); node.FieldNameForChild(i) == "name" && child.Type() == "identifier" {
				binding.names = append(binding.names, child)
			}
		}
		return binding, true
	}
	return goBinding{}, false
}

// key returns the overlay key of a name of the binding. It reports false
// for a name that binds nothing, as _ or a field.
func (b goBinding) key(name *sitter.Node, treeData []byte, scope scopeID, callGraph *CallGraph) (string, bool) {
	if scope == noScope || name.Type() != "identifier" || name.Content(treeData) == "_" {
		return "", false
	}
	text := name.Content(treeData)
	if !b.declares {
		if existing, ok := callGraph.locals.local(text, scope); ok {
			return existing.Namespace, true
		}
	}
	return callGraph.locals.key(scope, text), true
}

// goBindingProcessor binds the names of a declaration or an assignment to
// the values of the same position in the overlay, as bits to 2048 in
// bits := 2048. A binding with more names than values, as a, b := f(),
// declares its names with no value. It processes the children as
// processChildren does and gives the same result, so the main assignment
// graph and the edges do not change.
func goBindingProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	binding, ok := goBindingOf(node)
	if !ok {
		switch node.Type() {
		case "assignment_statement", "range_clause", "receive_statement":
			// A compound assignment, as n *= 2, computes the new value, and
			// a range or a receive with =, as for _, n = range sizes,
			// writes a value that the file cannot know.
			for _, name := range ts.NamedChildren(node.ChildByFieldName("left")) {
				callGraph.unknownLocal(name, treeData, metadata.scope)
			}
		}
		return processChildren(node, treeData, currentNamespace, callGraph, metadata)
	}

	// A binding with no values, as the name of a type switch, declares its
	// names before the cases that it holds.
	if binding.values == nil {
		binding.declare(treeData, metadata.scope, callGraph)
		return processChildren(node, treeData, currentNamespace, callGraph, metadata)
	}

	walk := goBindingWalk{binding: binding}
	result := processChildrenWith(node, treeData, currentNamespace, callGraph, metadata, walk.child)
	if binding.declares {
		binding.declare(treeData, metadata.scope, callGraph)
	}
	// A write with more names than values, as n, err = f(), writes values
	// that the file cannot know.
	if len(walk.values) != len(binding.names) {
		for _, name := range binding.names {
			callGraph.unknownLocal(name, treeData, metadata.scope)
		}
		return result
	}
	for i, name := range binding.names {
		key, ok := binding.key(name, treeData, metadata.scope, callGraph)
		if !ok {
			continue
		}
		// The assignment graph gives an unbound name of the function as its
		// own value, so n = n * 2 reads n back. It is no value of n.
		self := currentNamespace + namespaceSeparator + name.Content(treeData)
		bound := false
		for _, value := range walk.values[i] {
			if value.Namespace != self {
				callGraph.locals.bind(key, name, value)
				bound = true
			}
		}
		if !bound {
			callGraph.locals.saturated[key] = true
			continue
		}
		if !binding.declares {
			continue
		}
		if outer, ok := callGraph.locals.outer(key, name, treeData, metadata.scope); ok && goNested(node) {
			callGraph.locals.keepOuter(key, name, outer)
		}
	}
	return result
}

// goIncrementProcessor makes the name of n++ or n-- give no value.
func goIncrementProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	if node.NamedChildCount() > 0 {
		callGraph.unknownLocal(callGraph.unwrap(node.NamedChild(0)), treeData, metadata.scope)
	}
	return processChildren(node, treeData, currentNamespace, callGraph, metadata)
}

// goNested reports that a declaration sits in a block of its function, as
// bits := 512 in if x { ... }, or in the header of an if, a for or a
// switch. Block scope is not modelled, so such a name keeps the values of
// the outer name that it hides for some uses only.
func goNested(declaration *sitter.Node) bool {
	for node := declaration.Parent(); node != nil; node = node.Parent() {
		switch node.Type() {
		case "function_declaration", "method_declaration", "func_literal", "source_file":
			return false
		case "block":
			parent := node.Parent()
			return parent == nil || !slices.Contains([]string{"function_declaration", "method_declaration", "func_literal"}, parent.Type())
		case "var_declaration", "const_declaration", "var_spec_list", "expression_list":
		default:
			return true
		}
	}
	return false
}

// declare declares each name of the binding with no value.
func (b goBinding) declare(treeData []byte, scope scopeID, callGraph *CallGraph) {
	for _, name := range b.names {
		if key, ok := b.key(name, treeData, scope, callGraph); ok {
			callGraph.locals.declare(key, name)
		}
	}
}

// goBindingWalk processes the children of a binding as processChildren
// does, and keeps the values of each element of its list of values.
type goBindingWalk struct {
	binding goBinding
	values  [][]*assignmentNode
}

func (w *goBindingWalk) child(child *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if w.binding.values == nil || !child.Equal(w.binding.values) {
		return processNode(child, treeData, currentNamespace, callGraph, metadata)
	}
	return processChildrenWith(child, treeData, currentNamespace, callGraph, metadata, w.element)
}

func (w *goBindingWalk) element(element *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	result := processNode(element, treeData, currentNamespace, callGraph, metadata)
	if element.IsNamed() && !callGraph.profile.ignored[element.Type()] {
		w.values = append(w.values, callGraph.valuesOf(element, result, treeData, currentNamespace, metadata.scope))
	}
	return result
}

// goBindFileValues declares the top-level constants and variables, and
// binds those whose value is a literal or a name of an import, as keyBits
// in const keyBits = 2048. A function that uses a name before its
// declaration then reads it, and a parameter of the same name hides it.
// The walk binds the same values again, with no effect.
func goBindFileValues(root *sitter.Node, treeData []byte, callGraph *CallGraph) {
	for _, declaration := range ts.NamedChildren(root) {
		switch declaration.Type() {
		case "const_declaration", "var_declaration":
			goBindFileSpecs(declaration, treeData, callGraph)
		}
	}
}

func goBindFileSpecs(declaration *sitter.Node, treeData []byte, callGraph *CallGraph) {
	for _, spec := range ts.NamedChildren(declaration) {
		if spec.Type() == "var_spec_list" {
			goBindFileSpecs(spec, treeData, callGraph)
			continue
		}
		binding, ok := goBindingOf(spec)
		if !ok {
			continue
		}
		var values []*sitter.Node
		if binding.values != nil {
			values = ts.NamedChildren(binding.values)
		}
		for i, name := range binding.names {
			key, ok := binding.key(name, treeData, fileScope, callGraph)
			if !ok {
				continue
			}
			callGraph.locals.declare(key, name)
			if len(values) != len(binding.names) {
				continue
			}
			for _, value := range goStaticValues(values[i], treeData, callGraph) {
				callGraph.locals.bind(key, name, value)
			}
		}
	}
}

// goStaticValues returns the value of a literal, or of a name of an
// import, with no processor run.
func goStaticValues(expression *sitter.Node, treeData []byte, callGraph *CallGraph) []*assignmentNode {
	expression = callGraph.unwrap(expression)
	if callGraph.profile.literals[expression.Type()] {
		return []*assignmentNode{newAssignmentGraphNode(expression.Content(treeData), expression)}
	}
	if expression.Type() != "selector_expression" {
		return nil
	}
	root, names := goSelectorChain(expression, treeData, callGraph)
	if root == nil || root.Type() != "identifier" {
		return nil
	}
	namespaces, _ := goImportedNames(root, names, treeData, callGraph.FileName, callGraph)
	values := make([]*assignmentNode, len(namespaces))
	for i, namespace := range namespaces {
		values[i] = newAssignmentGraphNode(namespace, nil)
	}
	return values
}

// goCallExpressionProcessor adds the edges of a Go call, as os//WriteFile for
// os.WriteFile(name, data, 0644) and helper for helper(10). The value of a
// call of an import is the callee, as crypto//elliptic//P256 for
// elliptic.P256().
func goCallExpressionProcessor(callNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if callNode == nil {
		return newProcessorResult()
	}

	result := newProcessorResult()

	functionNode := callNode.ChildByFieldName("function")
	if functionNode == nil {
		return result
	}

	argumentsNode := callNode.ChildByFieldName("arguments")
	callArguments := []CallArgument{}
	if argumentsNode != nil {
		callArguments = resolveCallArguments(argumentsNode, treeData, currentNamespace, callGraph, metadata)
	}

	function := callGraph.unwrap(functionNode)

	// A chained call, as in ecdh.X25519().GenerateKey() or
	// openai.NewClient(k).Chat.Completions.New(), calls the inner function too
	if root := callGraph.unwrap(chainRoot(function, "selector_expression", "operand")); root != function && root != nil && callGraph.profile.valueRoots[root.Type()] {
		processNode(root, treeData, currentNamespace, callGraph, metadata)
	}

	var callees []string
	var reason UnresolvedReason
	unbound := false

	switch function.Type() {
	case "selector_expression":
		callees, reason = resolveGoSelectorExpression(function, treeData, currentNamespace, callGraph)
	case "identifier":
		callee, bound := resolveIdentifier(function.Content(treeData), currentNamespace, callGraph)
		callees, unbound = []string{callee}, !bound
	case "unary_expression":
		// (*T)(p) converts p to a pointer type and calls nothing
	default:
		if callGraph.profile.functionLiterals[function.Type()] {
			// The body of an immediately called function runs in the caller, as
			// in go func() { work() }()
			processFunctionBody(function, treeData, currentNamespace, callGraph, metadata)
			break
		}
		processNode(function, treeData, currentNamespace, callGraph, metadata)
		reason = UnresolvedComputedName
	}

	if len(callees) == 0 && reason != "" {
		callGraph.addUnresolved(currentNamespace, functionNode, function, treeData, reason)
	}

	hidden := goHidesImport(chainRoot(function, "selector_expression", "operand"), treeData, currentNamespace, metadata.scope, callGraph)
	for _, callee := range callees {
		ref := callGraph.reference(callee, CallCall, functionNode, callArguments)
		ref.Unbound = unbound
		callGraph.addCall(currentNamespace, nil, ref)
		if !hidden {
			result.addAssignments(callGraph.importedValue(callee))
		}
	}

	return result
}

// goCompositeLiteralProcessor adds a literal edge for a composite literal
// of an imported type, as crypto//tls//Config for &tls.Config{MinVersion:
// v}. The value of the literal is the type. A slice, an array or a map
// literal adds an edge for each element whose type the source elides, as
// {MinVersion: 1} in []*tls.Config{{MinVersion: 1}}, and gives no value. A
// literal of a type of the package adds no edge and gives no value. It
// processes the children as skipResultsProcessor does, so it adds no other
// edge.
//
// Known uncovered cases, which add no edge: a type of a dot import, as
// PSSOptions{} after import . "crypto/rsa"; a local alias of an imported
// type, as Alias{} after type Alias = tls.Config. A field that a later
// statement sets, as c.MinVersion = v after c := tls.Config{}, is no
// argument of the edge.
func goCompositeLiteralProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	result := newProcessorResult()
	if node == nil {
		return result
	}
	literal := goLiteral{node: node, typeNode: node.ChildByFieldName("type"), body: node.ChildByFieldName("body")}
	if callee, ok := literal.process(treeData, currentNamespace, callGraph, metadata); ok {
		result.addAssignments(callGraph.importedValue(callee))
	}
	return result
}

// goLiteral is a composite literal, or a literal value whose type the
// source elides. node is the node that holds the children: the composite
// literal, or the elided literal value, which is then also the body.
type goLiteral struct {
	node     *sitter.Node
	typeNode *sitter.Node
	body     *sitter.Node
	elided   bool
}

// process processes the children of the literal and adds its edge. It
// returns the callee of the edge.
func (l goLiteral) process(treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) (string, bool) {
	walk := goLiteralWalk{body: l.body, scope: metadata.scope}
	qualified, callee, typed := goImportedType(l.typeNode, treeData, currentNamespace, callGraph)
	if typed {
		walk.fields = []CallArgument{}
	} else {
		walk.elementType, walk.keyType = goElementTypes(l.typeNode)
		if walk.elementType == nil && walk.keyType == nil {
			skipResultsProcessor(l.node, treeData, currentNamespace, callGraph, metadata)
			return "", false
		}
	}
	walk.typed = typed
	if l.elided {
		processChildrenWith(l.body, treeData, currentNamespace, callGraph, metadata, walk.element)
	} else {
		processChildrenWith(l.node, treeData, currentNamespace, callGraph, metadata, walk.child)
	}
	if !typed {
		return "", false
	}

	// The site of a literal whose type the source elides is the literal
	// value, so each element has its own site.
	site := qualified
	if l.elided {
		site = l.body
	}
	ref := callGraph.reference(callee, CallLiteral, site, walk.fields)
	ref.Receiver = qualified.ChildByFieldName("package").Content(treeData)
	ref.Method = qualified.ChildByFieldName("name").Content(treeData)
	callGraph.addCall(currentNamespace, nil, ref)
	return callee, true
}

// goImportedType returns the qualified type of a composite literal and its
// namespace, when its package is an import, as tls.Config or gen.Box[int].
func goImportedType(typeNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) (*sitter.Node, string, bool) {
	if typeNode != nil && typeNode.Type() == "generic_type" {
		typeNode = typeNode.ChildByFieldName("type")
	}
	if typeNode == nil || typeNode.Type() != "qualified_type" {
		return nil, "", false
	}
	pkg, name := typeNode.ChildByFieldName("package"), typeNode.ChildByFieldName("name")
	if pkg == nil || name == nil {
		return nil, "", false
	}
	pkgName := pkg.Content(treeData)
	binding, ok := searchSymbolInScopeChain(pkgName, currentNamespace, callGraph)
	if !ok || !callGraph.imported(binding.Namespace) {
		return nil, "", false
	}
	return typeNode, goBoundNamespace(pkgName, binding, pkg, currentNamespace, callGraph) + namespaceSeparator + name.Content(treeData), true
}

// goElementTypes returns the types of the elements and of the keys of a
// slice, an array or a map type, when a literal value of the type can
// hold an imported type. A pointer type of an element gives the type it
// points to, as tls.Config for []*tls.Config.
func goElementTypes(typeNode *sitter.Node) (*sitter.Node, *sitter.Node) {
	if typeNode == nil {
		return nil, nil
	}
	switch typeNode.Type() {
	case "slice_type", "array_type", "implicit_length_array_type":
		return goElidedType(typeNode.ChildByFieldName("element")), nil
	case "map_type":
		return goElidedType(typeNode.ChildByFieldName("value")), goElidedType(typeNode.ChildByFieldName("key"))
	}
	return nil, nil
}

func goElidedType(typeNode *sitter.Node) *sitter.Node {
	if typeNode != nil && typeNode.Type() == "pointer_type" {
		typeNode = typeNode.NamedChild(0)
	}
	if typeNode == nil {
		return nil
	}
	switch typeNode.Type() {
	case "qualified_type", "generic_type", "slice_type", "array_type", "implicit_length_array_type", "map_type":
		return typeNode
	}
	return nil
}

// goLiteralWalk processes the children of a literal as processChildren
// does. A literal of an imported type keeps an argument for each element,
// at most maxObjectProperties. The limit is one of the model and records
// nothing. A slice, an array or a map literal processes each element whose
// type the source elides as a literal of the element type.
type goLiteralWalk struct {
	body   *sitter.Node
	scope  scopeID
	typed  bool
	fields []CallArgument

	elementType *sitter.Node
	keyType     *sitter.Node

	// key and value are the parts of the keyed element that the walk
	// processes, and valueResult the result of its value.
	key, value  *sitter.Node
	valueResult processorResult
}

func (w *goLiteralWalk) child(child *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if w.body == nil || !child.Equal(w.body) {
		return processNode(child, treeData, currentNamespace, callGraph, metadata)
	}
	return processChildrenWith(child, treeData, currentNamespace, callGraph, metadata, w.element)
}

// element processes an element of the body: a keyed element, as
// MinVersion: v, or a positional one.
func (w *goLiteralWalk) element(element *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	switch element.Type() {
	case "keyed_element":
		key, value, ok := goKeyedParts(element, callGraph.profile.ignored)
		if !ok {
			break
		}
		w.key, w.value, w.valueResult = key, value, newProcessorResult()
		result := processChildrenWith(element, treeData, currentNamespace, callGraph, metadata, w.part)
		w.add(goFieldName(key, treeData), value, w.valueResult, treeData, currentNamespace, callGraph)
		return result
	case "literal_element":
		result := w.item(element, w.elementType, treeData, currentNamespace, callGraph, metadata)
		w.add("", element, result, treeData, currentNamespace, callGraph)
		return result
	}
	return processNode(element, treeData, currentNamespace, callGraph, metadata)
}

func (w *goLiteralWalk) part(part *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	switch {
	case part.Equal(w.key):
		return w.item(part, w.keyType, treeData, currentNamespace, callGraph, metadata)
	case part.Equal(w.value):
		w.valueResult = w.item(part, w.elementType, treeData, currentNamespace, callGraph, metadata)
		return w.valueResult
	}
	return processNode(part, treeData, currentNamespace, callGraph, metadata)
}

// item processes an element, or the key of a keyed element. A literal
// value in it is a literal of typeNode.
func (w *goLiteralWalk) item(element, typeNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	value := goElementValue(element)
	if typeNode == nil || value.Equal(element) || value.Type() != "literal_value" {
		return processNode(element, treeData, currentNamespace, callGraph, metadata)
	}
	elided := goLiteral{node: value, typeNode: typeNode, body: value, elided: true}
	return processChildrenWith(element, treeData, currentNamespace, callGraph, metadata, elided.child)
}

func (l goLiteral) child(child *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if !child.Equal(l.node) {
		return processNode(child, treeData, currentNamespace, callGraph, metadata)
	}
	l.process(treeData, currentNamespace, callGraph, metadata)
	return newProcessorResult()
}

// add keeps the argument of an element of a literal of an imported type.
// A literal value in the element gives no value: its type is not known.
func (w *goLiteralWalk) add(name string, element *sitter.Node, result processorResult, treeData []byte, currentNamespace string, callGraph *CallGraph) {
	if !w.typed || len(w.fields) >= maxObjectProperties {
		return
	}
	argument := CallArgument{Values: []ArgumentValue{}}
	if value := goElementValue(element); value.Type() != "literal_value" {
		argument = callGraph.assignmentGraph.argumentOf(callGraph.valuesOf(value, result, treeData, currentNamespace, w.scope))
	}
	argument.Name = name
	w.fields = append(w.fields, argument)
}

// goKeyedParts returns the key and the value of a keyed element. A
// comment between them is no part.
func goKeyedParts(element *sitter.Node, ignored map[string]bool) (*sitter.Node, *sitter.Node, bool) {
	var key, value *sitter.Node
	for i := 0; i < int(element.NamedChildCount()); i++ {
		part := element.NamedChild(i)
		switch {
		case ignored[part.Type()]:
		case key == nil:
			key = part
		case value == nil:
			value = part
		default:
			return nil, nil, false
		}
	}
	return key, value, value != nil
}

// goElementValue returns the expression of an element, as v in the
// literal element of MinVersion: v.
func goElementValue(element *sitter.Node) *sitter.Node {
	if element.Type() == "literal_element" && element.NamedChildCount() == 1 {
		return element.NamedChild(0)
	}
	return element
}

// goFieldName returns the field that the key of a keyed element names. The
// type of the literal can be a map, so a name can be a key expression, as
// key in http.Header{key: v}. A key that is no name names none.
func goFieldName(key *sitter.Node, treeData []byte) string {
	key = goElementValue(key)
	if key.Type() == "identifier" || key.Type() == "field_identifier" {
		return key.Content(treeData)
	}
	return ""
}

// goOperatorProcessor gives the value of an operator as computedValues
// does, so a local name that the operator sets gets it too: the values of
// the operand of &, * and +, as crypto//tls//Config for &tls.Config{}, a
// negative literal for -1, and no value for !secure, ^mask, -x, <-ch or
// n * 2. The address of a local name, as &n, can write the name, so the
// name gives no value from then on.
func goOperatorProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	if node.Type() == "unary_expression" && node.Child(0).Type() == "&" {
		callGraph.unknownLocal(callGraph.unwrap(node.ChildByFieldName("operand")), treeData, metadata.scope)
	}
	values, changed := callGraph.computedValues(node, treeData)
	if !changed {
		return emptyProcessor(node, treeData, currentNamespace, callGraph, metadata)
	}
	skipResultsProcessor(node, treeData, currentNamespace, callGraph, metadata)
	result := newProcessorResult()
	result.addAssignments(values...)
	return result
}

// goSelectorProcessor gives the value of a selector in a value position. A
// selector whose root names an import gives the import and the names, as
// crypto//tls//VersionTLS12 for tls.VersionTLS12. A selector of a call, and
// a chain past maxMemberExpressionDepth, give no value. Any other selector
// gives the values of its operand.
func goSelectorProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}

	root, names := goSelectorChain(node, treeData, callGraph)
	switch {
	case root == nil:
		return skipResultsProcessor(node, treeData, currentNamespace, callGraph, metadata)
	case goHidesImport(root, treeData, currentNamespace, metadata.scope, callGraph):
		return skipResultsProcessor(node, treeData, currentNamespace, callGraph, metadata)
	case root.Type() == "identifier":
		if values, ok := goImportedNames(root, names, treeData, currentNamespace, callGraph); ok {
			result := newProcessorResult()
			for _, value := range values {
				result.addAssignments(callGraph.assignmentGraph.valueNode(value))
			}
			return result
		}
	case goComputedByCall(root, callGraph):
		return skipResultsProcessor(node, treeData, currentNamespace, callGraph, metadata)
	}
	return processChildren(node, treeData, currentNamespace, callGraph, metadata)
}

// goSelectorChain returns the first operand of a chain of selectors and the
// names of the chain, as tls and VersionTLS12 for tls.VersionTLS12. It
// looks through parentheses. Past maxMemberExpressionDepth it returns no
// operand.
func goSelectorChain(selector *sitter.Node, treeData []byte, callGraph *CallGraph) (*sitter.Node, []string) {
	var names []string
	node := callGraph.unwrap(selector)
	for depth := 0; node != nil && node.Type() == "selector_expression"; depth++ {
		field := node.ChildByFieldName("field")
		if depth > maxMemberExpressionDepth || field == nil {
			return nil, nil
		}
		names = append(names, field.Content(treeData))
		node = callGraph.unwrap(node.ChildByFieldName("operand"))
	}
	slices.Reverse(names)
	return node, names
}

// goImportedNames qualifies the names with the import that root resolves
// to, as crypto//rand//Reader for rand and Reader. It reports false for a
// root that names no import.
func goImportedNames(root *sitter.Node, names []string, treeData []byte, currentNamespace string, callGraph *CallGraph) ([]string, bool) {
	binding, ok := searchSymbolInScopeChain(root.Content(treeData), currentNamespace, callGraph)
	if !ok || !callGraph.imported(binding.Namespace) {
		return nil, false
	}
	targets := callGraph.receiverTargets(binding.Namespace, currentNamespace, root)
	return qualify(namespacesOf(targets), strings.Join(names, namespaceSeparator)), true
}

// goComputedByCall reports that the value of node is a part of the result
// of a call, as in f().x, f()[0] or f().(T).
func goComputedByCall(node *sitter.Node, callGraph *CallGraph) bool {
	for depth := 0; node != nil && depth <= maxMemberExpressionDepth; depth++ {
		switch node.Type() {
		case "call_expression":
			return true
		case "selector_expression", "index_expression", "type_assertion_expression":
			node = callGraph.unwrap(node.ChildByFieldName("operand"))
		default:
			return false
		}
	}
	return false
}

// resolveGoSelectorExpression resolves Go selector expressions like pkg.Func
// or obj.Method. A variable with more than one value gives one name for
// each value. It returns no name for a selector that it cannot resolve, and
// the reason.
func resolveGoSelectorExpression(selectorNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) ([]string, UnresolvedReason) {
	operandNode := callGraph.unwrap(selectorNode.ChildByFieldName("operand"))
	fieldNode := selectorNode.ChildByFieldName("field")
	if operandNode == nil || fieldNode == nil {
		return nil, UnresolvedUnknownReceiver
	}
	fieldName := fieldNode.Content(treeData)

	// A call or a selector as the operand is the base of the name, as in
	// ecdh.X25519().GenerateKey or client.Chat.Completions.New. A value
	// whose type the expression names, as T{}.M or x.(*T).M, has the type
	// as its base.
	switch operandNode.Type() {
	case "unary_expression", "composite_literal", "type_assertion_expression":
		if base, ok := goTypedOperand(operandNode, treeData, currentNamespace, callGraph); ok {
			return []string{base + namespaceSeparator + fieldName}, ""
		}
		return nil, UnresolvedUnknownReceiver
	case "call_expression":
		bases, reason := goCalleeOf(operandNode, treeData, currentNamespace, callGraph)
		return qualify(bases, fieldName), reason
	case "selector_expression":
		bases, reason := resolveGoSelectorExpression(operandNode, treeData, currentNamespace, callGraph)
		return qualify(bases, fieldName), reason
	case "identifier":
	default:
		return nil, UnresolvedUnknownReceiver
	}

	// An imported package or a variable
	operandName := operandNode.Content(treeData)
	if operandAssignment, operandResolved := searchSymbolInScopeChain(operandName, currentNamespace, callGraph); operandResolved {
		if targets := callGraph.receiverTargets(operandAssignment.Namespace, currentNamespace, selectorNode); len(targets) > 0 {
			return qualify(namespacesOf(targets), fieldName), ""
		}
	}

	// The scope chain does not know the operand, as a parameter or a local
	// variable. The name keeps the operand as written.
	callGraph.addUnresolved(currentNamespace, selectorNode, selectorNode, treeData, UnresolvedUnknownReceiver)
	return []string{operandName + namespaceSeparator + fieldName}, ""
}

// goTypedOperand returns the namespace of the type that an operand names:
// the type of a composite literal, as T in T{} or &T{}, or the type of a
// type assertion, as T in x.(*T).
func goTypedOperand(operand *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) (string, bool) {
	switch operand.Type() {
	case "unary_expression":
		inner := callGraph.unwrap(operand.ChildByFieldName("operand"))
		if inner == nil || inner.Type() != "composite_literal" {
			return "", false
		}
		return goTypedOperand(inner, treeData, currentNamespace, callGraph)
	}
	return goTypeNamespace(operand.ChildByFieldName("type"), treeData, currentNamespace, callGraph)
}

// goTypeNamespace returns the namespace of a named type or a generic
// function, as the import namespace and the name for pkg.T.
func goTypeNamespace(typeNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) (string, bool) {
	for typeNode != nil {
		switch typeNode.Type() {
		case "pointer_type", "parenthesized_type":
			typeNode = typeNode.NamedChild(0)
		case "generic_type":
			typeNode = typeNode.ChildByFieldName("type")
		case "type_identifier", "identifier":
			return goNameNamespace(typeNode, treeData, currentNamespace, callGraph), true
		case "qualified_type":
			pkg, name := typeNode.ChildByFieldName("package"), typeNode.ChildByFieldName("name")
			if pkg == nil || name == nil {
				return "", false
			}
			return goNameNamespace(pkg, treeData, currentNamespace, callGraph) + namespaceSeparator + name.Content(treeData), true
		default:
			return "", false
		}
	}
	return "", false
}

// goNameNamespace returns the value of a name in the scope chain, as the
// namespace of an import. A name that the scope chain does not bind, as a
// type of the package, keeps its name.
func goNameNamespace(nameNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) string {
	name := nameNode.Content(treeData)
	binding, ok := searchSymbolInScopeChain(name, currentNamespace, callGraph)
	if !ok {
		return name
	}
	return goBoundNamespace(name, binding, nameNode, currentNamespace, callGraph)
}

// goBoundNamespace returns the first value of the binding of a name, or
// the name when the binding has no value.
func goBoundNamespace(name string, binding *assignmentNode, nameNode *sitter.Node, currentNamespace string, callGraph *CallGraph) string {
	if targets := callGraph.receiverTargets(binding.Namespace, currentNamespace, nameNode); len(targets) > 0 {
		return targets[0].Namespace
	}
	return name
}

// goTypeConversionProcessor adds the call of a generic function with type
// arguments, as work[string](x), which the grammar parses as a conversion
// to a generic type. A conversion to a generic type calls no code, and its
// edge goes to the type. The value of a call of an import is the callee.
func goTypeConversionProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	result := newProcessorResult()
	if node == nil {
		return result
	}
	args := []CallArgument{}
	if operand := node.ChildByFieldName("operand"); operand != nil {
		var values []*assignmentNode
		for _, value := range processNode(operand, treeData, currentNamespace, callGraph, metadata).ImmediateAssignments {
			values = append(values, callGraph.assignmentGraph.terminals(value)...)
		}
		args = append(args, callGraph.assignmentGraph.argumentOf(values))
	}
	typeNode := node.ChildByFieldName("type")
	if typeNode == nil || typeNode.Type() != "generic_type" {
		return result
	}
	if callee, ok := goTypeNamespace(typeNode, treeData, currentNamespace, callGraph); ok {
		callGraph.addCall(currentNamespace, nil, callGraph.reference(callee, CallCall, typeNode.ChildByFieldName("type"), args))
		result.addAssignments(callGraph.importedValue(callee))
	}
	return result
}

// goCalleeOf returns the namespaces of the function of a Go call. It adds no
// edge.
func goCalleeOf(callNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) ([]string, UnresolvedReason) {
	function := callGraph.unwrap(callNode.ChildByFieldName("function"))
	if function == nil {
		return nil, UnresolvedUnknownReceiver
	}
	switch function.Type() {
	case "selector_expression":
		return resolveGoSelectorExpression(function, treeData, currentNamespace, callGraph)
	case "identifier":
		callee, _ := resolveIdentifier(function.Content(treeData), currentNamespace, callGraph)
		return []string{callee}, ""
	}
	return nil, UnresolvedUnknownReceiver
}

// goMethodDeclarationProcessor processes a method in the namespace of its
// receiver type, as file//ReceiverType//MethodName. A receiver with no type
// name puts the method in the current namespace.
func goMethodDeclarationProcessor(methodDefNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if methodDefNode == nil {
		return newProcessorResult()
	}

	methodNameNode := methodDefNode.ChildByFieldName("name")
	if methodNameNode == nil {
		log.Debugf("Go method declaration without name - %s", methodDefNode.Content(treeData))
		return newProcessorResult()
	}

	receiverNode := methodDefNode.ChildByFieldName("receiver")
	receiverType := extractGoReceiverType(receiverNode, treeData)

	methodName := methodNameNode.Content(treeData)

	methodNamespace := currentNamespace + namespaceSeparator + methodName
	if receiverType != "" {
		methodNamespace = currentNamespace + namespaceSeparator + receiverType + namespaceSeparator + methodName
	}

	callGraph.addDefinition(methodNamespace, methodDefNode)
	return processFunctionBody(methodDefNode, treeData, methodNamespace, callGraph, metadata)
}

// goFuncLiteralProcessor processes a function literal in a value position
// with no value, as a composite literal, in an overlay scope of its own.
func goFuncLiteralProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	return skipResultsProcessor(node, treeData, currentNamespace, callGraph, callGraph.enterFunction(node, treeData, currentNamespace, metadata))
}

// goHidesImport reports that node is a local name that hides an import of
// the same name, as rand in func f(rand io.Reader). Such a name gives no
// import value. Its callee stays the import, so the edges do not change.
func goHidesImport(node *sitter.Node, treeData []byte, currentNamespace string, scope scopeID, callGraph *CallGraph) bool {
	node = callGraph.unwrap(node)
	return node != nil && node.Type() == "identifier" && callGraph.hidesImport(node.Content(treeData), currentNamespace, scope)
}

// extractGoReceiverType returns the type name of a receiver, as MyType for
// (m *MyType) and for (m *MyType[T]).
func extractGoReceiverType(receiverNode *sitter.Node, treeData []byte) string {
	if receiverNode == nil {
		return ""
	}
	for i := 0; i < int(receiverNode.NamedChildCount()); i++ {
		if param := receiverNode.NamedChild(i); param.Type() == "parameter_declaration" {
			return goTypeName(param.ChildByFieldName("type"), treeData)
		}
	}
	return ""
}

// goTypeName returns the name of a named type, through a pointer and type
// arguments.
func goTypeName(typeNode *sitter.Node, treeData []byte) string {
	for typeNode != nil {
		switch typeNode.Type() {
		case "type_identifier":
			return typeNode.Content(treeData)
		case "pointer_type", "parenthesized_type":
			typeNode = typeNode.NamedChild(0)
		case "generic_type":
			typeNode = typeNode.ChildByFieldName("type")
		default:
			return ""
		}
	}
	return ""
}
