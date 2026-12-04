package callgraph

import (
	"strings"

	"github.com/safedep/code/core"
	"github.com/safedep/code/fileindex"
	"github.com/safedep/code/langcode"
	"github.com/safedep/dry/log"
	sitter "github.com/smacker/go-tree-sitter"
)

// JavaScript and TypeScript share their processors. A node type that only
// the TypeScript grammar has, as type_annotation, never comes from the
// JavaScript grammar.

var javascriptProfile = ecmascriptProfile(core.LanguageCodeJavascript, "")

var typescriptProfile = ecmascriptProfile(core.LanguageCodeTypescript, core.LanguageCodeJavascript)

func ecmascriptProfile(code, signatureFallback core.LanguageCode) languageProfile {
	return languageProfile{
		code:              code,
		separators:        []string{"/"},
		instanceKeyword:   "this",
		constructorMethod: "constructor",
		defaultExport:     "default",
		signatureFallback: signatureFallback,
		builtins:          langcode.Builtins(code),
		processors:        ecmascriptProcessors,
		literals: map[string]bool{
			"false": true, "null": true, "number": true, "string": true, "true": true, "undefined": true,
		},
		collections:   map[string]bool{"array": true},
		overlayScopes: true,
		declarations: map[string]childRef{
			"for_in_statement": named("left"),
			"catch_clause":     named("parameter"),
		},
		objects: map[string]objectShape{
			"object": {
				pair: "pair", key: named("key"), value: named("value"),
				keys:      map[string]bool{"property_identifier": true},
				numbers:   map[string]bool{"number": true},
				shorthand: "shorthand_property_identifier",
				spread:    "spread_element",
			},
		},
		ignored: map[string]bool{"comment": true, "import": true, "import_statement": true},
		reachable: map[string]bool{
			"program":                        true,
			"class_declaration":              true,
			"abstract_class_declaration":     true,
			"function_declaration":           true,
			"generator_function_declaration": true,
			"function_expression":            true,
			"arrow_function":                 true,
			"method_definition":              true,
		},
		transparent: map[string]childPosition{
			"parenthesized_expression": firstChild,
			"await_expression":         firstChild,
			"sequence_expression":      lastChild,
			"non_null_expression":      firstChild,
			"as_expression":            firstChild,
			"satisfies_expression":     firstChild,
		},
		members: map[string]memberShape{
			"member_expression":    {object: named("object"), name: named("property")},
			"subscript_expression": {object: named("object"), name: named("index"), index: true},
		},
		strings: stringShape{
			literals:       map[string]bool{"string": true, "template_string": true},
			fragments:      map[string]bool{"string_fragment": true},
			interpolations: map[string]bool{"template_substitution": true},
		},
		argumentList: "arguments",
		unary:        map[string]bool{"unary_expression": true},
		binary:       map[string]bool{"binary_expression": true},
		choices:      map[string]bool{"||": true, "&&": true, "??": true},
		opaque:       map[string]bool{"subscript_expression": true},
		functionLiterals: map[string]bool{
			"function_expression": true,
			"function":            true,
			"arrow_function":      true,
			"generator_function":  true,
		},
		valueRoots: map[string]bool{
			"call_expression": true,
			"new_expression":  true,
			"array":           true,
			"object":          true,
			"template_string": true,
		},
		literalReceivers: map[string]string{
			"string":          "String",
			"template_string": "String",
			"number":          "Number",
			"array":           "Array",
			"object":          "Object",
			"regex":           "RegExp",
		},
	}
}

// ecmascriptProcessors skip the type-level nodes of TypeScript, so a type
// gives no call edge.
var ecmascriptProcessors = map[string]nodeProcessor{
	"arrow_function":                  arrowFunctionProcessor,
	"assignment_expression":           assignmentProcessor,
	"augmented_assignment_expression": compoundWriteProcessor,
	"binary_expression":               binaryExpressionProcessor,
	"update_expression":               compoundWriteProcessor,
	"call_expression":                 jsCallExpressionProcessor,
	"class":                           classExpressionProcessor,
	"class_declaration":               classDefinitionProcessor,
	"function_declaration":            functionDefinitionProcessor,
	// A generator declaration has no edge of its own today. It still gets
	// an overlay scope of its own.
	"generator_function_declaration": functionLiteralProcessor,
	"lexical_declaration":            lexicalDeclarationProcessor,
	"member_expression":              memberExpressionProcessor,
	"method_definition":              jsMethodDefinitionProcessor,
	"new_expression":                 jsNewExpressionProcessor,
	"object":                         objectLiteralProcessor,
	"ternary_expression":             ternaryExpressionProcessor,
	"variable_declarator":            variableDeclaratorProcessor,
	"abstract_class_declaration":     classDefinitionProcessor,
	"enum_declaration":               skipResultsProcessor,
	"interface_declaration":          skipResultsProcessor,
	"public_field_definition":        skipResultsProcessor,
	"abstract_method_signature":      skippedProcessor,
	"accessibility_modifier":         skippedProcessor,
	"as_expression":                  typeAssertionProcessor,
	"class_heritage":                 skippedProcessor,
	"extends_clause":                 skippedProcessor,
	"extends_type_clause":            skippedProcessor,
	"implements_clause":              skippedProcessor,
	"interface_body":                 skippedProcessor,
	"override_modifier":              skippedProcessor,
	"predefined_type":                skippedProcessor,
	"readonly":                       skippedProcessor,
	"satisfies_expression":           typeAssertionProcessor,
	"type_alias_declaration":         skippedProcessor,
	"type_annotation":                skippedProcessor,
	"type_arguments":                 skippedProcessor,
	"type_identifier":                skippedProcessor,
}

// lexicalDeclarationProcessor processes each declarator of const, let or
// var.
func lexicalDeclarationProcessor(declarationNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if declarationNode == nil {
		return newProcessorResult()
	}

	for i := 0; uint32(i) < declarationNode.NamedChildCount(); i++ {
		declaratorNode := declarationNode.NamedChild(i)
		if declaratorNode != nil && declaratorNode.Type() == "variable_declarator" {
			processNode(declaratorNode, treeData, currentNamespace, callGraph, metadata)
		}
	}

	return newProcessorResult()
}

// jsCallExpressionProcessor adds the edges of a JavaScript call, as
// console//log for console.log("hello") and myFunc for myFunc(10).
func jsCallExpressionProcessor(callNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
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
	processJSChainRoot(function, treeData, currentNamespace, callGraph, metadata)

	var callees []string
	var reason UnresolvedReason
	unbound := false

	switch function.Type() {
	case "member_expression":
		callees, reason = resolveJSMemberExpression(function, treeData, currentNamespace, callGraph)
	case "subscript_expression":
		callees, reason = resolveJSSubscript(function, treeData, currentNamespace, callGraph, 0)
	case "identifier":
		name := function.Content(treeData)
		callee, bound := resolveIdentifier(name, currentNamespace, callGraph)
		callees, unbound = []string{callee}, !bound
		if name == "require" && !callGraph.profile.staticString(firstArgument(argumentsNode)) {
			callGraph.addUnresolved(currentNamespace, callNode, function, treeData, UnresolvedDynamicImport)
		}
	case "import":
		if module, ok := jsDynamicImport(argumentsNode, treeData, callGraph.profile); ok {
			callees = []string{module}
		} else {
			callGraph.addUnresolved(currentNamespace, callNode, function, treeData, UnresolvedDynamicImport)
		}
	case "super":
		callees = []string{"super"}
	default:
		if callGraph.profile.functionLiterals[function.Type()] {
			// The body of an immediately invoked function runs in the caller
			processFunctionBody(function, treeData, currentNamespace, callGraph, metadata)
			break
		}
		// The inner call is a call of its own, as foo in foo()()
		processNode(function, treeData, currentNamespace, callGraph, metadata)
		reason = UnresolvedComputedName
	}

	if len(callees) == 0 && reason != "" {
		callGraph.addUnresolved(currentNamespace, functionNode, function, treeData, reason)
	}

	kind := CallCall
	if function.Type() == "import" {
		kind = CallImport
	}
	for _, callee := range callees {
		ref := callGraph.reference(callee, kind, functionNode, callArguments)
		ref.Unbound = unbound
		callGraph.addCall(currentNamespace, nil, ref)
		// app.get() in const app = express() keeps the import.
		if kind == CallCall {
			result.addAssignments(callGraph.importedValue(callee))
		}
	}

	return result
}

// jsDynamicImport returns the module of a dynamic import, as in
// await import("x"), in the form of a Ruby require or a C# using: x//*.
// The import loads the module, but the names it binds are often out of
// reach, as in import("x").then(({ pipeline }) => pipeline()).
func jsDynamicImport(argumentsNode *sitter.Node, treeData []byte, profile *languageProfile) (string, bool) {
	module := firstArgument(argumentsNode)
	if !profile.staticString(module) {
		return "", false
	}
	name := strings.Trim(module.Content(treeData), "'\"`")
	if name == "" {
		return "", false
	}
	return profile.namespaceOf(name) + namespaceSeparator + "*", true
}

// resolveJSMemberExpression resolves JavaScript member expressions like
// obj.method or pkg.func. A variable with more than one value gives one name
// for each value. It returns no name for a member that it cannot resolve,
// and the reason.
func resolveJSMemberExpression(memberNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) ([]string, UnresolvedReason) {
	return resolveJSMemberExpressionWithDepth(memberNode, treeData, currentNamespace, callGraph, 0)
}

func resolveJSMemberExpressionWithDepth(memberNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, depth int) ([]string, UnresolvedReason) {
	if depth > maxMemberExpressionDepth {
		callGraph.truncate(TruncationMemberDepth, currentNamespace, memberNode)
		return nil, UnresolvedLimit
	}

	propertyNode := memberNode.ChildByFieldName("property")
	if propertyNode == nil {
		return nil, UnresolvedUnknownReceiver
	}

	bases, reason := jsReceiverOf(memberNode.ChildByFieldName("object"), memberNode, treeData, currentNamespace, callGraph, depth)
	return qualify(bases, propertyNode.Content(treeData)), reason
}

// resolveJSSubscript resolves a member that a string literal names, as
// obj['x'] to obj//x. An index that computes the name gives no name.
func resolveJSSubscript(subscriptNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, depth int) ([]string, UnresolvedReason) {
	if depth > maxMemberExpressionDepth {
		callGraph.truncate(TruncationMemberDepth, currentNamespace, subscriptNode)
		return nil, UnresolvedLimit
	}

	name, ok := callGraph.profile.memberName(subscriptNode.ChildByFieldName("index"), treeData)
	if !ok {
		return nil, UnresolvedComputedName
	}

	bases, reason := jsReceiverOf(subscriptNode.ChildByFieldName("object"), subscriptNode, treeData, currentNamespace, callGraph, depth)
	return qualify(bases, name), reason
}

// jsReceiverOf returns the namespaces of the object of member: the module
// of an import, the class of a value or the type of a literal. It returns
// no namespace for an object that it cannot resolve, and the reason.
func jsReceiverOf(object, member *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, depth int) ([]string, UnresolvedReason) {
	object = callGraph.unwrap(object)
	if object == nil {
		return nil, UnresolvedUnknownReceiver
	}
	if builtin, ok := callGraph.profile.literalReceivers[object.Type()]; ok {
		return []string{builtin}, ""
	}

	switch object.Type() {
	case "call_expression", "new_expression":
		// The value of a call or of an object creation is the base of the
		// member, as in crypto.createHash('md5').digest or new OpenAI().chat
		return jsValueOf(object, treeData, currentNamespace, callGraph, depth+1)
	case "member_expression":
		return resolveJSMemberExpressionWithDepth(object, treeData, currentNamespace, callGraph, depth+1)
	case "subscript_expression":
		return resolveJSSubscript(object, treeData, currentNamespace, callGraph, depth+1)
	case "identifier", "this", "super":
	default:
		return nil, UnresolvedUnknownReceiver
	}

	// An imported module or a variable
	objectName := object.Content(treeData)
	if objectAssignment, objectResolved := searchSymbolInScopeChain(objectName, currentNamespace, callGraph); objectResolved {
		if targets := callGraph.receiverTargets(objectAssignment.Namespace, currentNamespace, member); len(targets) > 0 {
			return namespacesOf(targets), ""
		}
	}

	// The scope chain does not know the object, as a parameter. The name
	// keeps the object as written.
	callGraph.addUnresolved(currentNamespace, member, member, treeData, UnresolvedUnknownReceiver)
	return []string{objectName}, ""
}

// processJSChainRoot processes the root of the member chain of a callee. A
// chained call, as in crypto.createHash('md5').digest(), calls the inner
// function too.
func processJSChainRoot(callee *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) {
	root := callee
	for depth := 0; root != nil && depth <= maxMemberExpressionDepth; depth++ {
		if root.Type() != "member_expression" && root.Type() != "subscript_expression" {
			break
		}
		root = callGraph.unwrap(root.ChildByFieldName("object"))
	}
	if root != callee && root != nil && callGraph.profile.valueRoots[root.Type()] {
		processNode(root, treeData, currentNamespace, callGraph, metadata)
	}
}

// jsValueOf returns the namespaces of the value of a call or an object
// creation: the called function or the created class. It adds no edge. It
// returns no namespace for a value that it cannot resolve, and the reason.
func jsValueOf(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, depth int) ([]string, UnresolvedReason) {
	if depth > maxMemberExpressionDepth {
		callGraph.truncate(TruncationMemberDepth, currentNamespace, node)
		return nil, UnresolvedLimit
	}

	field := "function"
	if node.Type() == "new_expression" {
		field = "constructor"
	}
	target := callGraph.unwrap(node.ChildByFieldName(field))
	if target == nil {
		return nil, UnresolvedUnknownReceiver
	}

	switch target.Type() {
	case "member_expression":
		return resolveJSMemberExpressionWithDepth(target, treeData, currentNamespace, callGraph, depth+1)
	case "subscript_expression":
		return resolveJSSubscript(target, treeData, currentNamespace, callGraph, depth+1)
	case "identifier":
		// An imported name resolves to its module, as OpenAI to openai
		if assignment, found := searchSymbolInScopeChain(target.Content(treeData), currentNamespace, callGraph); found {
			if targets := callGraph.receiverTargets(assignment.Namespace, currentNamespace, target); len(targets) > 0 {
				return namespacesOf(targets), ""
			}
		}
		callee, _ := resolveIdentifier(target.Content(treeData), currentNamespace, callGraph)
		return []string{callee}, ""
	}
	return nil, UnresolvedUnknownReceiver
}

// typeAssertionProcessor gives the value of the expression of x as T and of
// x satisfies T. The type holds no call.
func typeAssertionProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil || node.NamedChildCount() == 0 {
		return newProcessorResult()
	}
	return processNode(node.NamedChild(0), treeData, currentNamespace, callGraph, metadata)
}

// memberExpressionProcessor gives the property of each value of the object.
// jsCallExpressionProcessor handles a called member.
func memberExpressionProcessor(memberNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if memberNode == nil {
		return newProcessorResult()
	}

	objectNode := memberNode.ChildByFieldName("object")
	propertyNode := memberNode.ChildByFieldName("property")

	if objectNode == nil || propertyNode == nil {
		return newProcessorResult()
	}

	processJSChainRoot(memberNode, treeData, currentNamespace, callGraph, metadata)

	objectSymbol := objectNode.Content(treeData)
	propertyName := propertyNode.Content(treeData)

	targetObject, objectResolved := searchSymbolInScopeChain(objectSymbol, currentNamespace, callGraph)
	if !objectResolved {
		log.Debugf("Object not found in namespace for member expression - %s.%s", objectSymbol, propertyName)
		return newProcessorResult()
	}

	result := newProcessorResult()
	for _, resolvedObject := range callGraph.receiverTargets(targetObject.Namespace, currentNamespace, memberNode) {
		finalMemberNamespace := resolvedObject.Namespace + namespaceSeparator + propertyName
		result.addAssignments(callGraph.assignmentGraph.addNode(finalMemberNamespace, memberNode))
	}

	return result
}

// arrowValueWrappers are the nodes between an arrow function and the
// declarator or the assignment whose value is the arrow function, as the
// ternary in const f = c ? () => 1 : g.
var arrowValueWrappers = map[string]bool{
	"parenthesized_expression": true,
	"ternary_expression":       true,
	"binary_expression":        true,
	"await_expression":         true,
	"as_expression":            true,
	"satisfies_expression":     true,
	"non_null_expression":      true,
	"sequence_expression":      true,
}

// arrowFunctionProcessor processes an arrow function in the namespace of the
// name it gets, as arrowFunc in const arrowFunc = (x) => x, or else in the
// current namespace. A named arrow function is a node and an assignment, so
// a call of the name resolves to it. An arrow function in an argument, an
// object or an array is no value of the declarator, so it gets no name of
// it.
func arrowFunctionProcessor(arrowNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if arrowNode == nil {
		return newProcessorResult()
	}

	results := newProcessorResult()

	functionName := ""
	for parentNode := arrowNode.Parent(); parentNode != nil; parentNode = parentNode.Parent() {
		if parentNode.Type() == "variable_declarator" {
			if nameNode := parentNode.ChildByFieldName("name"); nameNode != nil {
				functionName = nameNode.Content(treeData)
			}
			break
		}
		if parentNode.Type() == "assignment_expression" {
			if leftNode := parentNode.ChildByFieldName("left"); leftNode != nil && leftNode.Type() == "identifier" {
				functionName = leftNode.Content(treeData)
			}
			break
		}
		if !arrowValueWrappers[parentNode.Type()] {
			break
		}
	}

	arrowFunctionNamespace := currentNamespace
	if functionName != "" {
		arrowFunctionNamespace = currentNamespace + namespaceSeparator + functionName

		callGraph.addDefinition(arrowFunctionNamespace, arrowNode)
	}

	results.addResults(processFunctionBody(arrowNode, treeData, arrowFunctionNamespace, callGraph, metadata))
	return results
}

// maxObjectDepth bounds the walk from an object up to the names that hold
// it, as a.b.c.
const maxObjectDepth = 8

// ObjectNames returns the names that lead to a JavaScript object, as [api]
// for the object of const api = {} and [api, routes] for api.routes. The
// module object of exports and module.exports, the prototype of a class
// and this add no name, so exports.go is the go of the module and
// A.prototype.go is the go of the class A. An object that no name holds,
// as an argument, adds no name. A function that a property of the object
// holds is keyed under these names, as api//go, in the call graph and in
// the file index.
func ObjectNames(object *sitter.Node, treeData []byte) []string {
	return objectNames(object, treeData, 0)
}

func objectNames(object *sitter.Node, treeData []byte, depth int) []string {
	if object == nil || depth > maxObjectDepth {
		return nil
	}
	switch object.Type() {
	case "identifier":
		if name := object.Content(treeData); name != "exports" {
			return []string{name}
		}
	case "member_expression":
		if object.Content(treeData) == "module.exports" {
			return nil
		}
		names := objectNames(object.ChildByFieldName("object"), treeData, depth+1)
		if property := object.ChildByFieldName("property"); property != nil && property.Content(treeData) != "prototype" {
			names = append(names, property.Content(treeData))
		}
		return names
	case "object":
		// A type of TypeScript, as { ... } satisfies Actions, or
		// parentheses, wrap the object and leave its names.
		parent := object.Parent()
		for parent != nil && typeWrappers[parent.Type()] {
			parent = parent.Parent()
		}
		switch {
		case parent == nil:
		case parent.Type() == "variable_declarator":
			if name := parent.ChildByFieldName("name"); name != nil && name.Type() == "identifier" {
				return []string{name.Content(treeData)}
			}
		case parent.Type() == "pair":
			if key := parent.ChildByFieldName("key"); key != nil {
				return append(objectNames(parent.Parent(), treeData, depth+1), key.Content(treeData))
			}
		case parent.Type() == "assignment_expression":
			return objectNames(parent.ChildByFieldName("left"), treeData, depth+1)
		}
	}
	return nil
}

// typeWrappers hold a value with a type or a check of TypeScript, as
// x satisfies T, x as T and x!, or in parentheses. The value is the value
// of the wrapper.
var typeWrappers = map[string]bool{
	"satisfies_expression": true, "as_expression": true, "non_null_expression": true,
	"parenthesized_expression": true, "type_assertion": true,
}

// jsMethodDefinitionProcessor processes a method of a class or of an object
// literal. A method of an object is keyed under the names that hold the
// object, as api//run in const api = { run() {} }, as a function that a
// property holds is.
func jsMethodDefinitionProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	if parent := node.Parent(); parent != nil && parent.Type() == "object" {
		for _, name := range ObjectNames(parent, treeData) {
			currentNamespace += namespaceSeparator + name
		}
	}
	return functionDefinitionProcessor(node, treeData, currentNamespace, callGraph, metadata)
}

// classExpressionProcessor processes a class expression, as the class in
// module.exports = class {} or in (B) => class extends B {}, as a class in
// its own namespace. Its name is the name that the file binds to it: the
// name of the declarator or of the class field, default for the whole
// module.exports and for export default, or the name of an export. A class
// that no such name holds gets an anonymous name. The value of the
// expression is the class, and a declarator of the same name needs no
// value.
func classExpressionProcessor(classNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	result := newProcessorResult()
	if classNode == nil {
		return result
	}
	name, declared := classExpressionName(classNode, treeData)
	if name == "" {
		line := int(classNode.StartPoint().Row) + 1
		for n := 1; name == "" || callGraph.Nodes[currentNamespace+namespaceSeparator+name] != nil; n++ {
			name = fileindex.Anonymous(line, n)
		}
	}
	namespace := currentNamespace + namespaceSeparator + name
	defineClass(classNode, treeData, namespace, callGraph, metadata)
	if !declared {
		result.addAssignments(callGraph.assignmentGraph.Assignments[namespace])
	}
	return result
}

// classExpressionName returns the name that the parent of a class
// expression binds to it, and whether a declarator binds it.
func classExpressionName(classNode *sitter.Node, treeData []byte) (string, bool) {
	parent := classNode.Parent()
	if parent == nil {
		return "", false
	}
	switch parent.Type() {
	case "variable_declarator":
		if name := parent.ChildByFieldName("name"); name != nil && name.Type() == "identifier" {
			return name.Content(treeData), true
		}
	case "public_field_definition", "field_definition":
		name := parent.ChildByFieldName("name")
		if name == nil {
			name = parent.ChildByFieldName("property")
		}
		if name != nil && name.Type() == "property_identifier" {
			return name.Content(treeData), false
		}
	case "export_statement":
		return "default", false
	case "assignment_expression":
		left := parent.ChildByFieldName("left")
		if left == nil || left.Type() != "member_expression" {
			break
		}
		if left.Content(treeData) == "module.exports" {
			return "default", false
		}
		object, property := left.ChildByFieldName("object"), left.ChildByFieldName("property")
		if object != nil && property != nil && (object.Content(treeData) == "exports" || object.Content(treeData) == "module.exports") {
			return property.Content(treeData), false
		}
	}
	return "", false
}

// jsNewExpressionProcessor adds the edge of an object creation to the
// class, as TestClass for new TestClass("test") and sqlite3//Database for
// new sqlite3.Database(':memory:'). The value of the creation is the class.
func jsNewExpressionProcessor(newNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if newNode == nil {
		return newProcessorResult()
	}

	result := newProcessorResult()

	constructorNode := newNode.ChildByFieldName("constructor")
	if constructorNode == nil {
		return result
	}

	argumentsNode := newNode.ChildByFieldName("arguments")
	callArguments := []CallArgument{}
	if argumentsNode != nil {
		callArguments = resolveCallArguments(argumentsNode, treeData, currentNamespace, callGraph, metadata)
	}

	var constructors []string
	var reason UnresolvedReason
	unbound := false

	callee := callGraph.unwrap(constructorNode)
	processJSChainRoot(callee, treeData, currentNamespace, callGraph, metadata)

	switch callee.Type() {
	case "member_expression":
		constructors, reason = resolveJSMemberExpression(callee, treeData, currentNamespace, callGraph)
	case "subscript_expression":
		constructors, reason = resolveJSSubscript(callee, treeData, currentNamespace, callGraph, 0)
	case "identifier":
		name, bound := resolveIdentifier(callee.Content(treeData), currentNamespace, callGraph)
		constructors, unbound = []string{name}, !bound
	default:
		processNode(callee, treeData, currentNamespace, callGraph, metadata)
		reason = UnresolvedComputedName
	}

	if len(constructors) == 0 && reason != "" {
		callGraph.addUnresolved(currentNamespace, constructorNode, callee, treeData, reason)
	}

	for _, constructor := range constructors {
		ref := callGraph.reference(constructor, CallNew, constructorNode, callArguments)
		ref.Unbound = unbound
		callGraph.addCall(currentNamespace, nil, ref)

		if classAssignment, classResolved := searchSymbolInScopeChain(constructor, currentNamespace, callGraph); classResolved {
			result.addAssignments(classAssignment)
		}
	}

	return result
}
