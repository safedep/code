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
		"class_declaration":               javaClassProcessor,
		"compact_constructor_declaration": javaConstructorProcessor,
		"constructor_declaration":         javaConstructorProcessor,
		"enum_constant":                   enumConstantProcessor,
		"enum_declaration":                javaClassProcessor,
		"explicit_constructor_invocation": explicitConstructorInvocationProcessor,
		"interface_declaration":           javaClassProcessor,
		"local_variable_declaration":      localVariableDeclarationProcessor,
		"method_reference":                skippedProcessor,
		"method_declaration":              javaMethodDeclarationProcessor,
		"method_invocation":               methodInvocationProcessor,
		"object_creation_expression":      objectCreationExpressionProcessor,
		"record_declaration":              javaClassProcessor,
		"scoped_type_identifier":          scopedIdentifierProcessor,
		"ternary_expression":              ternaryExpressionProcessor,
		"type_arguments":                  skippedProcessor,
		"type_identifier":                 skippedProcessor,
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
	argumentList:    "argument_list",
	qualifiedValues: javaQualifiedValues,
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
		callGraph.recordParameterTypes(namespace, node, treeData)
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
	callGraph.recordParameterTypes(namespace, node, treeData)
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
	callGraph.recordDeclaratorTypes(currentNamespace, declarationNode, false, treeData)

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
	callGraph.recordFieldTypes(currentNamespace, body, treeData)
	for _, member := range ts.NamedChildren(body) {
		if member.Type() == "method_declaration" {
			callGraph.recordTypeParameters(currentNamespace, member, treeData)
			callGraph.recordParameterTypes(currentNamespace, member, treeData)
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

// declaredTypes holds the declared types of the names of a Java file: the
// local variables, the parameters and the fields. A key is the namespace
// of the call graph that declares the name and the name, as
// A.java//A//run//g for a local of the method run and A.java//A//g for a
// field of the class A. A lookup walks the namespace chain, so a local
// hides a field. Block scope is not modelled: two declarations of one name
// in one method, or in two overloads of it, give both types. Only the
// receiver types of calls read the table, so no edge changes.
//
// The parameters and the fields of an anonymous class go to the namespace
// that creates it, where its methods run.
//
// Known uncovered cases, which give no type: a var declaration, a lambda
// or a catch parameter, and the variable of an enhanced for or of a
// resource.
type declaredTypes struct {
	entries map[string]*declaredType

	// names holds each declared name, so a call on any other name costs
	// one lookup. typeParameters holds the keys of the type parameters of
	// the classes and the methods, as A.java//A//T, and typeParameterNames
	// their names.
	names              map[string]bool
	typeParameters     map[string]bool
	typeParameterNames map[string]bool

	// full marks a table past maxOverlayNodes entries. A declaration past
	// the limit is lost, so an outer name could answer for it, and the
	// table gives no more type.
	full bool
}

type declaredType struct {
	types []string
	field bool
}

func (cg *CallGraph) declaredTypes() *declaredTypes {
	if cg.types == nil {
		cg.types = &declaredTypes{
			entries:            make(map[string]*declaredType),
			names:              make(map[string]bool),
			typeParameters:     make(map[string]bool),
			typeParameterNames: make(map[string]bool),
		}
	}
	return cg.types
}

// recordType adds the type that a declaration in namespace gives a name.
// At most maxLocalValues types for one key: past it the key keeps the
// first ones, as the limits of the model record nothing.
func (cg *CallGraph) recordType(namespace string, nameNode, typeNode *sitter.Node, field bool, treeData []byte) {
	if nameNode == nil || typeNode == nil {
		return
	}
	typ := cg.javaTypeNamespace(typeNode, namespace, treeData)
	if typ == "" {
		return
	}
	t := cg.declaredTypes()
	if t.full {
		return
	}
	name := nameNode.Content(treeData)
	key := namespace + namespaceSeparator + name
	entry, exists := t.entries[key]
	if !exists {
		if len(t.entries) >= maxOverlayNodes {
			t.full = true
			cg.truncate(TruncationLocalValues, key, nameNode)
			return
		}
		entry = &declaredType{field: field}
		t.entries[key] = entry
		t.names[name] = true
	}
	if len(entry.types) < maxLocalValues && !slices.Contains(entry.types, typ) {
		entry.types = append(entry.types, typ)
	}
}

// receiverTypes returns the declared types of the object of a call: a
// name, or a field of this, as g in g.initialize(2048) or this.g in
// this.g.initialize(2048).
func (cg *CallGraph) receiverTypes(object *sitter.Node, currentNamespace string, treeData []byte) []string {
	t := cg.types
	if t == nil || t.full || object == nil {
		return nil
	}
	fieldOnly := false
	if object.Type() == "field_access" {
		this := object.ChildByFieldName("object")
		if this == nil || this.Type() != "this" {
			return nil
		}
		object, fieldOnly = object.ChildByFieldName("field"), true
	}
	if object == nil || object.Type() != "identifier" {
		return nil
	}
	name := object.Content(treeData)
	if !t.names[name] {
		return nil
	}
	var keyArray [256]byte
	for namespace := currentNamespace; ; {
		key := append(append(append(keyArray[:0], namespace...), namespaceSeparator...), name...)
		if entry, ok := t.entries[string(key)]; ok && (entry.field || !fieldOnly) {
			return slices.Clip(entry.types)
		}
		end := strings.LastIndex(namespace, namespaceSeparator)
		if end < 0 {
			return nil
		}
		namespace = namespace[:end]
	}
}

// recordTypeParameters adds the type parameters of a class or a method,
// as T in class Box<T>, so a name of that type gives no type.
func (cg *CallGraph) recordTypeParameters(namespace string, declaration *sitter.Node, treeData []byte) {
	parameters := declaration.ChildByFieldName("type_parameters")
	if parameters == nil {
		return
	}
	t := cg.declaredTypes()
	for _, parameter := range ts.NamedChildren(parameters) {
		if parameter.Type() != "type_parameter" || parameter.NamedChildCount() == 0 {
			continue
		}
		name := parameter.NamedChild(0).Content(treeData)
		t.typeParameters[namespace+namespaceSeparator+name] = true
		t.typeParameterNames[name] = true
	}
}

// typeParameter reports that a type parameter of namespace or of a
// namespace around it has the name.
func (t *declaredTypes) typeParameter(name, namespace string) bool {
	if t == nil || !t.typeParameterNames[name] {
		return false
	}
	var keyArray [256]byte
	for {
		key := append(append(append(keyArray[:0], namespace...), namespaceSeparator...), name...)
		if t.typeParameters[string(key)] {
			return true
		}
		end := strings.LastIndex(namespace, namespaceSeparator)
		if end < 0 {
			return false
		}
		namespace = namespace[:end]
	}
}

// javaTypeNamespace returns the namespace of a declared class type, as
// java//security//KeyPairGenerator for KeyPairGenerator when the file
// imports it, or java//util//List for List<String>. A class that the file
// does not import keeps its name. var, a type parameter, a primitive type
// and an array type give none.
func (cg *CallGraph) javaTypeNamespace(typeNode *sitter.Node, namespace string, treeData []byte) string {
	if typeNode.Type() == "generic_type" && typeNode.NamedChildCount() > 0 {
		typeNode = typeNode.NamedChild(0)
	}
	switch typeNode.Type() {
	case "type_identifier":
		name := typeNode.Content(treeData)
		if name == "var" || cg.types.typeParameter(name, namespace) {
			return ""
		}
		return cg.qualifiedTypeNamespace(name, namespace)
	case "scoped_type_identifier":
		return cg.qualifiedTypeNamespace(strings.ReplaceAll(fileindex.WithoutTypeArguments(typeNode.Content(treeData)), ".", namespaceSeparator), namespace)
	}
	return ""
}

// qualifiedTypeNamespace gives the first name of a qualified type its
// value in the scope chain, as the namespace of its import.
func (cg *CallGraph) qualifiedTypeNamespace(qualified, namespace string) string {
	root, rest, qualifiedName := strings.Cut(qualified, namespaceSeparator)
	binding, ok := searchSymbolInScopeChain(root, namespace, cg)
	if !ok {
		return qualified
	}
	targets := cg.assignmentGraph.resolve(binding.Namespace)
	if len(targets) != 1 {
		return qualified
	}
	if !qualifiedName {
		return targets[0].Namespace
	}
	return targets[0].Namespace + namespaceSeparator + rest
}

// recordParameterTypes adds the types of the formal parameters of a method
// or a constructor, whose body runs in namespace.
func (cg *CallGraph) recordParameterTypes(namespace string, declaration *sitter.Node, treeData []byte) {
	parameters := declaration.ChildByFieldName("parameters")
	if parameters == nil {
		return
	}
	for _, parameter := range ts.NamedChildren(parameters) {
		if parameter.Type() == "formal_parameter" {
			cg.recordType(namespace, parameter.ChildByFieldName("name"), parameter.ChildByFieldName("type"), false, treeData)
		}
	}
}

// recordDeclaratorTypes adds the type of each name of a local variable or
// a field declaration, as g and h in KeyPairGenerator g, h.
func (cg *CallGraph) recordDeclaratorTypes(namespace string, declaration *sitter.Node, field bool, treeData []byte) {
	typeNode := declaration.ChildByFieldName("type")
	if typeNode == nil {
		return
	}
	for _, declarator := range ts.NamedChildren(declaration) {
		if declarator.Type() == "variable_declarator" {
			cg.recordType(namespace, declarator.ChildByFieldName("name"), typeNode, field, treeData)
		}
	}
}

// javaClassProcessor records the type parameters and the field types of a
// class before it processes the class, so a method that the class declares
// before a field reads the type of the field.
func javaClassProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	if name := node.ChildByFieldName("name"); name != nil {
		classNamespace := currentNamespace + namespaceSeparator + name.Content(treeData)
		callGraph.recordTypeParameters(classNamespace, node, treeData)
		callGraph.recordFieldTypes(classNamespace, node.ChildByFieldName("body"), treeData)
	}
	return classDefinitionProcessor(node, treeData, currentNamespace, callGraph, metadata)
}

// recordFieldTypes adds the types of the fields of a class body. The
// fields of an enum follow its constants.
func (cg *CallGraph) recordFieldTypes(classNamespace string, body *sitter.Node, treeData []byte) {
	if body == nil {
		return
	}
	for _, member := range ts.NamedChildren(body) {
		switch member.Type() {
		case "field_declaration", "constant_declaration":
			cg.recordDeclaratorTypes(classNamespace, member, true, treeData)
		case "enum_body_declarations":
			cg.recordFieldTypes(classNamespace, member, treeData)
		}
	}
}
