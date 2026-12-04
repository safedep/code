package callgraph

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/safedep/code/core"
	"github.com/safedep/code/fileindex"
	"github.com/safedep/code/langcode"
	"github.com/safedep/code/pkg/ts"
	"github.com/safedep/dry/log"
	sitter "github.com/smacker/go-tree-sitter"
)

var javaProfile = languageProfile{
	code:            core.LanguageCodeJava,
	separators:      []string{"."},
	instanceKeyword: "this",
	entryFunction:   "main",
	builtins:        langcode.Builtins(langcode.Java),
	processors: map[string]nodeProcessor{
		"assignment_expression":           assignmentProcessor,
		"catch_formal_parameter":          javaDeclarationProcessor,
		"class_declaration":               javaClassProcessor,
		"compact_constructor_declaration": javaConstructorProcessor,
		"constructor_declaration":         javaConstructorProcessor,
		"enum_constant":                   enumConstantProcessor,
		"enhanced_for_statement":          javaDeclarationProcessor,
		"enum_declaration":                javaClassProcessor,
		"explicit_constructor_invocation": explicitConstructorInvocationProcessor,
		"instanceof_expression":           javaDeclarationProcessor,
		"interface_declaration":           javaClassProcessor,
		"lambda_expression":               javaDeclarationProcessor,
		"local_variable_declaration":      localVariableDeclarationProcessor,
		"method_reference":                skippedProcessor,
		"method_declaration":              javaMethodDeclarationProcessor,
		"method_invocation":               methodInvocationProcessor,
		"object_creation_expression":      objectCreationExpressionProcessor,
		"record_declaration":              javaClassProcessor,
		"record_pattern_component":        javaDeclarationProcessor,
		"resource":                        javaDeclarationProcessor,
		"scoped_type_identifier":          scopedIdentifierProcessor,
		"ternary_expression":              ternaryExpressionProcessor,
		"type_arguments":                  skippedProcessor,
		"type_identifier":                 skippedProcessor,
		"type_pattern":                    javaDeclarationProcessor,
		"update_expression":               compoundWriteProcessor,
		"variable_declarator":             variableDeclaratorProcessor,
	},
	literals: map[string]bool{
		"binary_integer_literal":         true,
		"character_literal":              true,
		"decimal_floating_point_literal": true,
		"decimal_integer_literal":        true,
		"false":                          true,
		"hex_floating_point_literal":     true,
		"hex_integer_literal":            true,
		"octal_integer_literal":          true,
		"string_literal":                 true,
		"true":                           true,
	},
	ignored: map[string]bool{"import_declaration": true, "package_declaration": true, "line_comment": true, "block_comment": true},
	reachable: map[string]bool{
		"program":                 true,
		"class_declaration":       true,
		"method_declaration":      true,
		"constructor_declaration": true,
	},
	members: map[string]memberShape{
		"method_invocation": {object: named("object"), name: named("name")},
	},
	transparent:      map[string]childPosition{"parenthesized_expression": firstChild},
	argumentList:     "argument_list",
	unary:            map[string]bool{"unary_expression": true},
	binary:           map[string]bool{"binary_expression": true},
	opaque:           map[string]bool{"array_access": true, "switch_expression": true},
	functionLiterals: map[string]bool{"lambda_expression": true},
	qualifiedValues:  javaQualifiedValues,
}

// javaQualifiedValues gives the value of a qualified constant in an
// argument, as org//example//Names//TLS for Names.TLS when the file imports
// org.example.Names: the namespace of the first name and the fields. A
// first name that the scope chain does not bind keeps its name, as
// Constants//TLS for a class of the package. A chain that starts at this
// or at a call gives no such value.
func javaQualifiedValues(expression *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) ([]string, bool) {
	var fields []string
	node := expression
	for depth := 0; node != nil && node.Type() == "field_access"; depth++ {
		field := node.ChildByFieldName("field")
		if depth > maxMemberExpressionDepth || field == nil {
			return nil, false
		}
		fields = append(fields, field.Content(treeData))
		node = node.ChildByFieldName("object")
	}
	if node == nil || node.Type() != "identifier" || len(fields) == 0 {
		return nil, false
	}
	slices.Reverse(fields)
	suffix := strings.Join(fields, namespaceSeparator)
	root := node.Content(treeData)
	// identifierProcessor gives a name that the scope chain does not bind
	// a node of its own, with no value. Such a node binds nothing.
	binding, ok := searchSymbolInScopeChain(root, currentNamespace, callGraph)
	if !ok || binding.kind == "identifier" && len(binding.AssignedTo) == 0 {
		return []string{root + namespaceSeparator + suffix}, true
	}
	// A name with many values gives none, and a literal value has no
	// field. It records no truncation, as the value limits of an argument
	// record none.
	targets := callGraph.assignmentGraph.resolve(binding.Namespace)
	if len(targets) > maxPolymorphicResolutions {
		return []string{}, true
	}
	var names []string
	for _, target := range targets {
		if !callGraph.assignmentGraph.literals[target.kind] {
			names = append(names, target.Namespace+namespaceSeparator+suffix)
		}
	}
	return names, true
}

// scopedIdentifierProcessor gives the namespace of a qualified type name, as
// java//awt//event//MouseEvent. The first segment resolves through the scope
// chain. A first segment with no binding names a type with no import.
func scopedIdentifierProcessor(scopedIdentifierNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if scopedIdentifierNode == nil {
		return newProcessorResult()
	}

	targetObjectIdentifier, objectQualifierNamespace, err := disectScopedIdentifierQualifier(scopedIdentifierNode, treeData, currentNamespace, callGraph)
	if err != nil {
		log.Debugf("error resolving scoped identifier %s - %v", scopedIdentifierNode.Content(treeData), err)
	}

	targetObject, objectResolved := searchSymbolInScopeChain(targetObjectIdentifier, currentNamespace, callGraph)
	if objectResolved {
		resolvedObjects := callGraph.assignmentGraph.resolve(targetObject.Namespace)

		result := newProcessorResult()
		for _, resolvedObject := range resolvedObjects {
			finalIdentifierNamespace := resolvedObject.Namespace + namespaceSeparator + objectQualifierNamespace
			result.addAssignments(callGraph.assignmentGraph.addNode(finalIdentifierNamespace, scopedIdentifierNode))
		}
		return result
	}

	importNamespace := targetObjectIdentifier + namespaceSeparator + objectQualifierNamespace
	log.Debugf("Scoped identifier %s - fallback to fully qualified import - %s", scopedIdentifierNode.Content(treeData), importNamespace)

	result := newProcessorResult()
	result.addAssignments(callGraph.assignmentGraph.addNode(importNamespace, scopedIdentifierNode))

	return result
}

// disectScopedIdentifierQualifier splits a qualified type name into its first
// segment and the namespace of the rest, as java and awt//event//MouseEvent.
func disectScopedIdentifierQualifier(scopedTypeIdentifierNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) (string, string, error) {
	if scopedTypeIdentifierNode == nil {
		return "", "", fmt.Errorf("scopedIdentifierResolver - node is nil")
	}

	if scopedTypeIdentifierNode.Type() != "scoped_type_identifier" {
		return "", "", fmt.Errorf("invalid node type for scoped identifier resolver - %s", scopedTypeIdentifierNode.Type())
	}

	qualifierList := []string{}
	disectScopedIdentifierQualifierUtil(scopedTypeIdentifierNode, treeData, currentNamespace, callGraph, &qualifierList)

	if len(qualifierList) == 0 {
		return "", "", fmt.Errorf("could not resolve qualifiers for scoped identifier - %s", scopedTypeIdentifierNode.Content(treeData))
	}

	return qualifierList[0], strings.Join(qualifierList[1:], namespaceSeparator), nil
}

func disectScopedIdentifierQualifierUtil(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, qualifierList *[]string) {
	if node.Type() != "scoped_type_identifier" {
		return
	}
	for i := 0; uint32(i) < node.ChildCount(); i++ {
		childNode := node.Child(i)
		switch childNode.Type() {
		case "scoped_type_identifier":
			disectScopedIdentifierQualifierUtil(childNode, treeData, currentNamespace, callGraph, qualifierList)
		case "type_identifier":
			*qualifierList = append(*qualifierList, childNode.Content(treeData))
		}
	}
}

// javaMethodDeclarationProcessor processes a method with a body. An
// abstract method or a method of an interface with no body runs no code,
// so it is no definition. A call of it reaches the methods that override
// it. The types of its type parameters and of its parameters go to the
// namespace of the method, which functionDefinitionProcessor makes.
func javaMethodDeclarationProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil || node.ChildByFieldName("body") == nil {
		return newProcessorResult()
	}
	if name := node.ChildByFieldName("name"); name != nil {
		namespace := currentNamespace + namespaceSeparator + name.Content(treeData)
		callGraph.recordTypeParameters(namespace, node, treeData)
		callGraph.recordParameterTypes(namespace, node, parameterDeclaration, treeData)
	}
	return functionDefinitionProcessor(node, treeData, currentNamespace, callGraph, metadata)
}

// javaConstructorProcessor processes a constructor as the <init> method of
// its class, whose body runs in the key of the constructor.
func javaConstructorProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	namespace := callGraph.defineConstructor(currentNamespace, node)
	callGraph.recordTypeParameters(namespace, node, treeData)
	callGraph.recordParameterTypes(namespace, node, parameterDeclaration, treeData)
	return processFunctionBody(node, treeData, namespace, callGraph, metadata)
}

// enumConstantProcessor processes a constant of an enum. A constant with a
// class body is a class of its own under the enum, as Op//PLUS, so its
// methods override the methods of the enum. Its arguments run in the scope
// of the enum.
func enumConstantProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	if args := node.ChildByFieldName("arguments"); args != nil {
		resolveCallArguments(args, treeData, currentNamespace, callGraph, metadata)
	}
	if node.ChildByFieldName("body") != nil {
		classDefinitionProcessor(node, treeData, currentNamespace, callGraph, metadata)
	}
	return newProcessorResult()
}

// explicitConstructorInvocationProcessor adds the call of super(...) in a
// constructor, which runs the constructor of the base class. this(...)
// runs another constructor of the class, which has the same key.
func explicitConstructorInvocationProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	args := resolveCallArguments(node.ChildByFieldName("arguments"), treeData, currentNamespace, callGraph, metadata)
	if constructor := node.ChildByFieldName("constructor"); constructor != nil && constructor.Type() == superKeyword {
		callGraph.addUnboundCall(currentNamespace, superKeyword, CallCall, constructor, args)
	}
	return newProcessorResult()
}

// objectCreationExpressionProcessor adds the edge of new SomeClass() to the
// class. The value of the creation is the class. A class that the scope
// chain does not bind, as a class of the package, keeps its name. The
// methods of an anonymous class body run in the scope of the creation,
// because the graph has no name for the class.
func objectCreationExpressionProcessor(objectCreationNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if objectCreationNode == nil {
		return newProcessorResult()
	}
	for _, child := range ts.NamedChildren(objectCreationNode) {
		if child.Type() == "class_body" {
			processAnonymousClassBody(child, treeData, currentNamespace, callGraph, metadata)
		}
	}

	argsResult := []CallArgument{}

	argumentsNode := objectCreationNode.ChildByFieldName("arguments")
	if argumentsNode != nil {
		argsResult = resolveCallArguments(argumentsNode, treeData, currentNamespace, callGraph, metadata)
	}

	result := newProcessorResult()

	markClassAssignment := func(classAssignmentNode *assignmentNode) {
		if classAssignmentNode != nil {
			result.ImmediateAssignments = append(result.ImmediateAssignments, classAssignmentNode)
		}
	}

	constructedClassNode := objectCreationNode.ChildByFieldName("type")
	if constructedClassNode != nil {
		constructedClassName := constructedClassNode.Content(treeData)

		classNode, classResolvedBySearch := searchSymbolInScopeChain(constructedClassName, currentNamespace, callGraph)
		if classResolvedBySearch {
			callGraph.addEdge(currentNamespace, CallNew, constructedClassNode, classNode.Namespace, nil, argsResult)
			markClassAssignment(classNode)
		} else if constructedClassNode.Type() == "scoped_type_identifier" {
			scopedIdentifierResult := scopedIdentifierProcessor(constructedClassNode, treeData, currentNamespace, callGraph, metadata)
			for _, scopedIdentifierAssignment := range scopedIdentifierResult.ImmediateAssignments {
				callGraph.addEdge(currentNamespace, CallNew, constructedClassNode, scopedIdentifierAssignment.Namespace, nil, argsResult)
				markClassAssignment(scopedIdentifierAssignment)
			}
		} else if name := fileindex.WithoutTypeArguments(constructedClassName); name != "" {
			callGraph.addUnboundCall(currentNamespace, strings.ReplaceAll(name, ".", namespaceSeparator), CallNew, constructedClassNode, argsResult)
		}
	}

	return result
}

// localVariableDeclarationProcessor records the declared type of each name
// and processes the first declarator. The type, as int in int a = 1, gives
// no value.
func localVariableDeclarationProcessor(declarationNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if declarationNode == nil {
		return newProcessorResult()
	}
	callGraph.recordDeclaratorTypes(currentNamespace, declarationNode, localDeclaration, treeData)

	declaratorNode := declarationNode.ChildByFieldName("declarator")
	if declaratorNode != nil {
		processNode(declaratorNode, treeData, currentNamespace, callGraph, metadata)
	}

	return newProcessorResult()
}

// processMethodArgs gives the arguments of a method invocation.
func processMethodArgs(methodInvocationNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) []CallArgument {
	argumentsNode := methodInvocationNode.ChildByFieldName("arguments")
	if argumentsNode == nil {
		return []CallArgument{}
	}

	return resolveCallArguments(argumentsNode, treeData, currentNamespace, callGraph, metadata)
}

// methodInvocationProcessor adds the edges of a Java method call. In a chain,
// as in xyz.method1().method2(), it resolves only the first call of the chain,
// xyz//method1, because the value of a call is out of reach.
func methodInvocationProcessor(methodInvocationNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if methodInvocationNode == nil {
		return newProcessorResult()
	}

	argsResult := processMethodArgs(methodInvocationNode, treeData, currentNamespace, callGraph, metadata)

	methodNameNode := methodInvocationNode.ChildByFieldName("name")
	if methodNameNode == nil {
		log.Debugf("Method invocation without name - %s", methodInvocationNode.Content(treeData))
		return newProcessorResult()
	}
	methodName := methodNameNode.Content(treeData)

	if object := methodInvocationNode.ChildByFieldName("object"); object != nil {
		resolveQualifiedInvocation(methodInvocationNode, object, methodName, argsResult, treeData, currentNamespace, callGraph, metadata)
		return newProcessorResult()
	}

	functionAssignmentNode, functionResolvedBySearch := searchSymbolInScopeChain(methodName, currentNamespace, callGraph)
	if functionResolvedBySearch {
		callGraph.addEdge(
			currentNamespace, CallCall, methodInvocationNode,
			functionAssignmentNode.Namespace, nil,
			argsResult,
		)
		return newProcessorResult()
	}

	// A name that the scope chain does not bind is a method of the class
	// or of a base class, or a method that a static import names. The link
	// step resolves it.
	callGraph.addUnboundCall(currentNamespace, methodName, CallCall, methodInvocationNode, argsResult)
	return newProcessorResult()
}

// resolveQualifiedInvocation adds the edges of a method call with an
// object, as a.b.m() or a.m1().m2(). It processes the arguments of each
// call of a chain, and resolves the first call of the chain on its object
// creation or on the names of its object, with the arguments of that call.
func resolveQualifiedInvocation(invocation, object *sitter.Node, methodName string, args []CallArgument, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) {
	recordChainedCalls(invocation, treeData, currentNamespace, callGraph)
	chained := false
	for object.Type() == "method_invocation" {
		// The edge goes to the first call of the chain, so it carries the
		// arguments of that call. The arguments of a call between the first
		// and the last are processed twice in a chain of three or more, as
		// before; a fix would change the edges inside them.
		args = processMethodArgs(object, treeData, currentNamespace, callGraph, metadata)
		chained = true
		next := object.ChildByFieldName("object")
		if next == nil || next.Type() != "method_invocation" {
			break
		}
		processMethodArgs(next, treeData, currentNamespace, callGraph, metadata)
		object = next
	}

	if creation, calledMethod := createdReceiver(object, methodName, chained, treeData); creation != nil {
		for _, class := range createdClasses(creation, treeData, currentNamespace, callGraph, metadata) {
			callGraph.addEdge(currentNamespace, CallCall, invocation, class+namespaceSeparator+calledMethod, nil, args)
		}
		return
	}

	qualifier := resolveQualifierObjectFieldaccess(object, treeData)
	receiver := object
	// The first call of a chain names its callee by its object and its
	// name. Its arguments are no part of the name.
	if object.Type() == "method_invocation" {
		qualifier = invocationNamespace(object, treeData)
		receiver = object.ChildByFieldName("object")
	}
	receiverTypes := callGraph.receiverTypes(receiver, currentNamespace, treeData)
	for _, namespace := range receiverNamespaces(qualifier, currentNamespace, callGraph) {
		callee := namespace
		if !chained {
			callee = namespace + namespaceSeparator + methodName
		}
		ref := callGraph.reference(callee, CallCall, invocation, args)
		ref.ReceiverTypes = receiverTypes
		callGraph.addCall(currentNamespace, nil, ref)
	}
}

// createdClasses returns the classes that an object creation makes an
// instance of. A class with no import, as one of the same package or of
// java.lang, keeps its name.
func createdClasses(creation *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) []string {
	created := objectCreationExpressionProcessor(creation, treeData, currentNamespace, callGraph, metadata)
	var classes []string
	for _, class := range created.ImmediateAssignments {
		for _, target := range callGraph.assignmentGraph.resolve(class.Namespace) {
			classes = append(classes, target.Namespace)
		}
	}
	if typeNode := creation.ChildByFieldName("type"); len(classes) == 0 && typeNode != nil {
		classes = append(classes, strings.ReplaceAll(fileindex.WithoutTypeArguments(typeNode.Content(treeData)), ".", namespaceSeparator))
	}
	return classes
}

// receiverNamespaces returns the namespaces that the qualifier of a call
// names: each value of its first name, with the names after it. A first
// name with no binding is the root of a qualified name, as sun in
// sun.reflect.Method.
func receiverNamespaces(qualifier, currentNamespace string, callGraph *CallGraph) []string {
	qualifiers := strings.Split(qualifier, namespaceSeparator)
	root := qualifiers[0]
	rootNode, bound := searchSymbolInScopeChain(root, currentNamespace, callGraph)
	var values []*assignmentNode
	if bound {
		values = callGraph.assignmentGraph.resolve(rootNode.Namespace)
	} else {
		callGraph.addNode(root, nil)
		values = callGraph.assignmentGraph.resolve(root)
	}
	if len(qualifiers) == 1 && !bound {
		return []string{root}
	}
	rest := strings.Join(qualifiers[1:], namespaceSeparator)
	var out []string
	for _, value := range values {
		if len(qualifiers) == 1 {
			out = append(out, value.Namespace)
		} else {
			out = append(out, value.Namespace+namespaceSeparator+rest)
		}
	}
	return out
}

// processAnonymousClassBody processes the members of an anonymous class in
// the scope that creates it. The body of each method runs there too.
func processAnonymousClassBody(body *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) {
	callGraph.recordFieldTypes(currentNamespace, body, anonymousFieldDeclaration, treeData)
	for _, member := range ts.NamedChildren(body) {
		if member.Type() == "method_declaration" {
			callGraph.recordTypeParameters(currentNamespace, member, treeData)
			callGraph.recordParameterTypes(currentNamespace, member, localDeclaration, treeData)
			processFunctionBody(member, treeData, currentNamespace, callGraph, metadata)
			continue
		}
		processNode(member, treeData, currentNamespace, callGraph, metadata)
	}
}

// recordChainedCalls records each call of a chain on the value of the call
// before it, as exec in Runtime.getRuntime().exec(), as a call on an
// unknown receiver. The graph keeps only the first call of the chain, and
// the value of a call is out of reach. The record sits at the name of the
// method, so it does not hide the first call at the start of the chain.
func recordChainedCalls(invocation *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph) {
	for node := invocation; node != nil && node.Type() == "method_invocation"; node = node.ChildByFieldName("object") {
		object := node.ChildByFieldName("object")
		if object == nil || object.Type() != "method_invocation" {
			return
		}
		if name := node.ChildByFieldName("name"); name != nil {
			callGraph.addUnresolved(currentNamespace, name, node, treeData, UnresolvedUnknownReceiver)
		}
	}
}

// createdReceiver returns the object creation that receives the first call
// of a chain, and the name of that call. In new Builder("k").build(), the
// call is Builder//build. A chain with no object creation at its root
// returns nil.
func createdReceiver(qualifier *sitter.Node, methodName string, chained bool, treeData []byte) (*sitter.Node, string) {
	if chained && qualifier.Type() == "method_invocation" {
		name := qualifier.ChildByFieldName("name")
		if name == nil {
			return nil, ""
		}
		qualifier, methodName = qualifier.ChildByFieldName("object"), name.Content(treeData)
	}
	if qualifier == nil || qualifier.Type() != "object_creation_expression" {
		return nil, ""
	}
	return qualifier, methodName
}

// invocationNamespace returns the namespace of the callee of a method
// invocation as written, as java//util//Logger//getLogger for
// java.util.Logger.getLogger("x").
func invocationNamespace(invocation *sitter.Node, treeData []byte) string {
	name := invocation.ChildByFieldName("name")
	if name == nil {
		return ""
	}
	object := invocation.ChildByFieldName("object")
	if object == nil {
		return name.Content(treeData)
	}
	return resolveQualifierObjectFieldaccess(object, treeData) + namespaceSeparator + name.Content(treeData)
}

var methodInvocationNormaliserRegexp = regexp.MustCompile(`[-()\n ]`)

// resolveQualifierObjectFieldaccess gives the namespace of the object of a
// method invocation with no parentheses, as xyz//attr//fncall for
// xyz.attr.fncall().
func resolveQualifierObjectFieldaccess(invokedObjNode *sitter.Node, treeData []byte) string {
	if invokedObjNode == nil {
		return ""
	}

	normalisedString := methodInvocationNormaliserRegexp.ReplaceAllString(invokedObjNode.Content(treeData), "")

	return strings.ReplaceAll(normalisedString, ".", namespaceSeparator)
}
