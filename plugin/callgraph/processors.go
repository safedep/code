package callgraph

import (
	"strconv"
	"strings"

	"github.com/safedep/code/pkg/ts"
	"github.com/safedep/dry/log"
	sitter "github.com/smacker/go-tree-sitter"
)

const (
	// The depth limits stop the recursion on deep chains, as in generated
	// JavaScript.
	maxMemberExpressionDepth = 10
	maxAttributeDepth        = 10
	maxProcessingDepth       = 50

	// maxPolymorphicResolutions limits the values of one variable that a
	// member call resolves, so that the names do not multiply.
	maxPolymorphicResolutions = 20
)

type processorMetadata struct {
	insideClass     bool
	insideFunction  bool
	processingDepth int

	// scope is the overlay scope of the node: the file, a function or a
	// class. Each function, named or not, has a scope of its own, so two
	// callbacks in one namespace do not share their local names. Only the
	// overlay uses it, so the edges do not change. functionParent is the
	// scope that a function in a class body chains to: a method does not
	// see the names of its class body.
	scope          string
	functionParent string
}

// scopeOf returns the overlay scope of the metadata.
func (cg *CallGraph) scopeOf(metadata processorMetadata) string {
	if metadata.scope == "" {
		return cg.FileName
	}
	return metadata.scope
}

// enterFunction returns the metadata of the body of a function: a new
// overlay scope, with the parameters declared in it.
func (cg *CallGraph) enterFunction(function *sitter.Node, treeData []byte, currentNamespace string, metadata processorMetadata) processorMetadata {
	parent := metadata.functionParent
	if parent == "" {
		parent = cg.scopeOf(metadata)
	}
	metadata.scope = parent + namespaceSeparator + "#" + strconv.FormatUint(uint64(function.StartByte()), 10)
	metadata.functionParent = ""
	cg.declareParameters(function, treeData, currentNamespace, metadata.scope)
	return metadata
}

// enterClass returns the metadata of the body of a class: a new overlay
// scope that the methods of the class do not chain to.
func (cg *CallGraph) enterClass(class *sitter.Node, metadata processorMetadata) processorMetadata {
	if metadata.functionParent == "" {
		metadata.functionParent = cg.scopeOf(metadata)
	}
	metadata.scope = cg.scopeOf(metadata) + namespaceSeparator + "%" + strconv.FormatUint(uint64(class.StartByte()), 10)
	return metadata
}

type processorResult struct {
	ImmediateAssignments []*assignmentNode

	// Properties are the properties of an object literal or a dictionary.
	// A parent gives them on only when its value is the object, as for
	// parentheses.
	Properties []CallArgument
}

func newProcessorResult() processorResult {
	return processorResult{
		ImmediateAssignments: []*assignmentNode{},
	}
}

// addAssignments adds the nodes that exist. The assignment graph returns nil
// past its node limit.
func (pr *processorResult) addAssignments(nodes ...*assignmentNode) {
	for _, node := range nodes {
		if node != nil {
			pr.ImmediateAssignments = append(pr.ImmediateAssignments, node)
		}
	}
}

func (pr *processorResult) addResults(results ...processorResult) {
	for _, result := range results {
		pr.ImmediateAssignments = append(pr.ImmediateAssignments, result.ImmediateAssignments...)
	}
}

type nodeProcessor func(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult

// processNode processes node with the processor of its type in the profile
// of the language, or else with a grammar-neutral processor.
func processNode(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}

	return callGraph.profile.processorOf(node)(node, treeData, currentNamespace, callGraph, metadata)
}

// processorOf returns the processor of the type of node in the profile.
// Past the processors of the profile come the literals, the collections and
// the ignored nodes of the profile, and then the processors of the node
// types that have one meaning in every grammar. A token, as a keyword or a
// mark, holds no call.
func (p *languageProfile) processorOf(node *sitter.Node) nodeProcessor {
	nodeType := node.Type()
	if processor, ok := p.processors[nodeType]; ok {
		return processor
	}
	switch {
	case p.literals[nodeType]:
		return literalValueProcessor
	case p.collections[nodeType]:
		return skipResultsProcessor
	case p.ignored[nodeType], !node.IsNamed():
		return skippedProcessor
	case p.functionLiterals[nodeType]:
		return functionLiteralProcessor
	}
	if _, ok := p.declarations[nodeType]; ok {
		return declarationProcessor
	}
	switch nodeType {
	case "identifier":
		return identifierProcessor
	case "expression_statement":
		return expressionStatementProcessor
	}
	return emptyProcessor
}

func processChildren(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	return processChildrenWith(node, treeData, currentNamespace, callGraph, metadata, processNode)
}

// processChildrenWith processes each child of node with process, under the
// depth limit and the deadline of processChildren, and gives the results of
// the children to the parent.
func processChildrenWith(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata, process nodeProcessor) processorResult {
	if node == nil || callGraph.ctxErr != nil {
		return newProcessorResult()
	}

	// The depth limit stops a stack overflow on deep nesting.
	if metadata.processingDepth > maxProcessingDepth {
		callGraph.truncate(TruncationDepth, currentNamespace, node)
		return newProcessorResult()
	}

	childrenResults := newProcessorResult()
	childMetadata := metadata
	childMetadata.processingDepth++

	for i := 0; i < int(node.ChildCount()); i++ {
		if callGraph.stopped() {
			break
		}
		child := node.Child(i)
		result := process(child, treeData, currentNamespace, callGraph, childMetadata)
		childrenResults.addResults(result)
		if result.Properties != nil || childrenResults.Properties != nil {
			if _, transparent := callGraph.profile.transparent[node.Type()]; transparent && child.IsNamed() {
				childrenResults.Properties = result.Properties
			}
		}
	}

	return childrenResults
}

// functionLiteralProcessor processes a function with no processor of its
// own, as emptyProcessor does, in an overlay scope of its own.
func functionLiteralProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	return emptyProcessor(node, treeData, currentNamespace, callGraph, callGraph.enterFunction(node, treeData, currentNamespace, metadata))
}

// declarationProcessor declares the names that a loop, a catch or a with
// statement binds, and then processes the node as emptyProcessor does.
func declarationProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	scope := callGraph.scopeOf(metadata)
	for _, name := range declaredNames(callGraph.profile.declarations[node.Type()].of(node)) {
		callGraph.declareLocal(name, treeData, currentNamespace, scope)
	}
	return emptyProcessor(node, treeData, currentNamespace, callGraph, metadata)
}

// skipResultsProcessor processes the children and gives no result to the
// parent.
func skipResultsProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}

	processChildren(node, treeData, currentNamespace, callGraph, metadata)
	return newProcessorResult()
}

// expressionStatementProcessor processes a statement and gives no result to
// the parent. At module level it processes each child with no depth step,
// so the calls of a long script stay in the graph.
func expressionStatementProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}

	if !metadata.insideFunction && !metadata.insideClass {
		for i := 0; i < int(node.ChildCount()); i++ {
			if child := node.Child(i); child != nil {
				processNode(child, treeData, currentNamespace, callGraph, metadata)
			}
		}
	} else {
		processChildren(node, treeData, currentNamespace, callGraph, metadata)
	}

	return newProcessorResult()
}

// emptyProcessor processes the children and gives their results to the
// parent.
func emptyProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}

	return processChildren(node, treeData, currentNamespace, callGraph, metadata)
}

// skippedProcessor is the processor of a node with no calls below it.
func skippedProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	return newProcessorResult()
}

// literalValueProcessor gives the literal as its value. A literal belongs to
// no scope, so its namespace is its text. The interpolations of a string
// literal run, as danger() in "${danger()}".
func literalValueProcessor(literalNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if literalNode == nil {
		return newProcessorResult()
	}
	for i := 0; i < int(literalNode.NamedChildCount()); i++ {
		if child := literalNode.NamedChild(i); callGraph.profile.strings.interpolations[child.Type()] {
			processNode(child, treeData, currentNamespace, callGraph, metadata)
		}
	}

	result := newProcessorResult()
	result.addAssignments(callGraph.assignmentGraph.addNode(literalNode.Content(treeData), literalNode))
	return result
}

// classDefinitionProcessor processes a class in its own namespace. The class
// is in the assignment graph too, so a call of the class name resolves to
// its constructor.
func classDefinitionProcessor(classDefNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if classDefNode == nil {
		return newProcessorResult()
	}

	classNameNode := classDefNode.ChildByFieldName("name")
	if classNameNode == nil {
		log.Debugf("Class definition without name - %s", classDefNode.Content(treeData))
		return newProcessorResult()
	}

	defineClass(classDefNode, treeData, currentNamespace+namespaceSeparator+classNameNode.Content(treeData), callGraph, metadata)
	return newProcessorResult()
}

// defineClass adds a class in its namespace and processes its body there.
func defineClass(classDefNode *sitter.Node, treeData []byte, classNamespace string, callGraph *CallGraph, metadata processorMetadata) {
	callGraph.addNode(classNamespace, classDefNode)
	callGraph.assignmentGraph.addNode(classNamespace, classDefNode)
	callGraph.classConstructors[classNamespace] = true

	if keyword := callGraph.profile.instanceKeyword; keyword != "" {
		callGraph.addNode(classNamespace+namespaceSeparator+keyword, nil)
	}

	classBody := classDefNode.ChildByFieldName("body")
	if classBody == nil {
		log.Debugf("Class definition without body - %s", classDefNode.Content(treeData))
		return
	}

	metadata.insideClass = true
	processChildren(classBody, treeData, classNamespace, callGraph, callGraph.enterClass(classDefNode, metadata))
}

// functionDefinitionProcessor processes a function or a method in its own
// namespace. The instance calls a method, the class calls its constructor
// method and the root namespace calls the entry function of the language.
func functionDefinitionProcessor(functionDefNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if functionDefNode == nil {
		return newProcessorResult()
	}

	functionNameNode := functionDefNode.ChildByFieldName("name")
	if functionNameNode == nil {
		log.Debugf("Function definition without name - %s", functionDefNode.Content(treeData))
		return newProcessorResult()
	}

	funcName := functionNameNode.Content(treeData)
	functionNamespace := currentNamespace + namespaceSeparator + funcName
	profile := callGraph.profile

	// The edge from the root comes first, so the entry function gets no
	// edge from the instance.
	if profile.rootCallsFunctions || (profile.entryFunction != "" && funcName == profile.entryFunction) {
		callGraph.addSyntheticEdge(callGraph.FileName, functionNamespace, functionDefNode)
	}

	if callGraph.addDefinition(functionNamespace, functionDefNode) {
		if metadata.insideClass {
			if keyword := profile.instanceKeyword; keyword != "" {
				instanceNamespace := currentNamespace + namespaceSeparator + keyword + namespaceSeparator + funcName
				callGraph.addSyntheticEdge(instanceNamespace, functionNamespace, functionDefNode)
			}
			if profile.constructorMethod != "" && funcName == profile.constructorMethod {
				callGraph.addSyntheticEdge(currentNamespace, functionNamespace, functionDefNode)
			}
		}
	}

	return processFunctionBody(functionDefNode, treeData, functionNamespace, callGraph, metadata)
}

// assignmentProcessor assigns the values of the right side to the left
// side. A member on the left, as in xyz.attr = 1, resolves to the member of
// each value of its object, xyz//attr.
func assignmentProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}

	leftNode := node.ChildByFieldName("left")
	if leftNode == nil {
		log.Debugf("Assignment without left node - %s", node.Content(treeData))
		return newProcessorResult()
	}

	rightNode := node.ChildByFieldName("right")
	if rightNode == nil {
		log.Debugf("Assignment without right node - %s", node.Content(treeData))
		return newProcessorResult()
	}

	// A tuple on the left, as in a, b = 1, 2, is one name. The values do not
	// go to their names.
	assigneeNodes := []*assignmentNode{}
	if callGraph.profile.memberAssignees[leftNode.Type()] {
		assigneeNodes = processNode(leftNode, treeData, currentNamespace, callGraph, metadata).ImmediateAssignments
	}

	if len(assigneeNodes) == 0 {
		fallback := callGraph.assignmentGraph.addNode(currentNamespace+namespaceSeparator+leftNode.Content(treeData), leftNode)
		if fallback == nil {
			return newProcessorResult()
		}
		assigneeNodes = []*assignmentNode{fallback}
	}

	result := processNode(rightNode, treeData, currentNamespace, callGraph, metadata)
	callGraph.recordProperties(leftNode, rightNode, result, treeData, currentNamespace, callGraph.scopeOf(metadata), callGraph.profile.assignmentDeclares)
	for _, assigneeNode := range assigneeNodes {
		for _, immediateAssignment := range result.ImmediateAssignments {
			callGraph.assignmentGraph.addAssignment(assigneeNode.Namespace, nil, immediateAssignment.Namespace, nil)
		}
	}

	return newProcessorResult()
}

// ternaryExpressionProcessor gives the values of both branches. The
// condition gives no value.
func ternaryExpressionProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}

	processNode(node.ChildByFieldName("condition"), treeData, currentNamespace, callGraph, metadata)

	result := newProcessorResult()
	result.addResults(
		processNode(node.ChildByFieldName("consequence"), treeData, currentNamespace, callGraph, metadata),
		processNode(node.ChildByFieldName("alternative"), treeData, currentNamespace, callGraph, metadata),
	)
	return result
}

// identifierProcessor gives the binding of a name in the scope chain. A name
// with no binding becomes a new name in the current namespace.
func identifierProcessor(identifierNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if identifierNode == nil {
		return newProcessorResult()
	}

	result := newProcessorResult()
	if assignment, found := searchSymbolInScopeChain(identifierNode.Content(treeData), currentNamespace, callGraph); found {
		result.ImmediateAssignments = append(result.ImmediateAssignments, assignment)
		return result
	}

	result.addAssignments(callGraph.assignmentGraph.addNode(currentNamespace+namespaceSeparator+identifierNode.Content(treeData), identifierNode))

	return result
}

// resolveCallArguments gives one CallArgument for each argument, in the
// order of the call, with the terminal values of the argument. An argument
// with no value keeps its place as an empty CallArgument. A comment gets no
// CallArgument. The name of a named argument is no value.
func resolveCallArguments(argumentsListNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) []CallArgument {
	if argumentsListNode == nil {
		return []CallArgument{}
	}

	// The arguments of a Python call can be one generator, as in
	// sum(x for x in y). The generator is no list of arguments.
	if argumentsListNode.Type() != callGraph.profile.argumentList {
		log.Debugf("Expected %s node, got %s for %s", callGraph.profile.argumentList, argumentsListNode.Type(), argumentsListNode.Content(treeData))
		return []CallArgument{}
	}

	children := ts.NamedChildren(argumentsListNode)
	result := make([]CallArgument, 0, len(children))
	for _, childNode := range children {
		if callGraph.profile.ignored[childNode.Type()] {
			continue
		}

		name, valueNode := callGraph.profile.argument(childNode, treeData)
		childProcessorResult := processNode(valueNode, treeData, currentNamespace, callGraph, metadata)

		scope := callGraph.scopeOf(metadata)
		argument := callGraph.assignmentGraph.argumentOf(callGraph.valuesOf(valueNode, childProcessorResult, treeData, currentNamespace, scope))
		argument.Name = name
		argument.Properties = callGraph.propertiesOf(valueNode, childProcessorResult, treeData, scope)
		result = append(result, argument)
	}

	return result
}

// valuesOf returns the terminal values of an expression and the result of
// its processor. A local name that the overlay holds gives the values of
// the overlay. The operands of an expression are its values, as 5 and
// time//Second for 5 * time.Second, or 1 and 10 for 1 << (10 * (iota + 1)).
func (cg *CallGraph) valuesOf(expression *sitter.Node, result processorResult, treeData []byte, currentNamespace, scope string) []*assignmentNode {
	expression = cg.unwrap(expression)
	if values, ok := cg.localValues(expression, treeData, currentNamespace, scope); ok {
		return values
	}
	values := []*assignmentNode{}
	for _, node := range result.ImmediateAssignments {
		values = append(values, cg.assignmentGraph.terminals(node)...)
	}
	return values
}

// searchSymbolInScopeChain finds symbol in the scope chain of the
// assignment graph, because the assignment graph also holds the imported
// names.
func searchSymbolInScopeChain(symbol string, currentNamespace string, callGraph *CallGraph) (*assignmentNode, bool) {
	return callGraph.assignmentGraph.lookup(symbol, currentNamespace)
}

// lookup finds symbol in the scope chain of currentNamespace.
// It looks in the current namespace and then in each parent namespace, as
// a//b//c//x, then a//b//x, a//x and x.
func (ag *assignmentGraph) lookup(symbol string, currentNamespace string) (*assignmentNode, bool) {
	if symbol == "" {
		return nil, false
	}

	// scopes holds the end of each scope of the chain, from the outermost:
	// the start of each separator, as strings.Split finds them, and the end
	// of the namespace. The keys go through one buffer, so a miss allocates
	// nothing.
	var scopesArray [16]int
	scopes := scopesArray[:0]
	for start := 0; ; {
		i := strings.Index(currentNamespace[start:], namespaceSeparator)
		if i < 0 {
			break
		}
		scopes = append(scopes, start+i)
		start += i + len(namespaceSeparator)
	}
	scopes = append(scopes, len(currentNamespace))

	var keyArray [256]byte
	for i := len(scopes) - 1; i >= 0; i-- {
		key := append(append(append(keyArray[:0], currentNamespace[:scopes[i]]...), namespaceSeparator...), symbol...)
		if node, exists := ag.Assignments[string(key)]; exists {
			return node, true
		}
	}
	node, exists := ag.Assignments[symbol]
	return node, exists
}

// variableDeclaratorProcessor assigns the values of the initializer to the
// declared name.
func variableDeclaratorProcessor(declaratorNode *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if declaratorNode == nil {
		return newProcessorResult()
	}

	accumulatedResult := newProcessorResult()

	declaredValueNode := declaratorNode.ChildByFieldName("value")
	if declaredValueNode != nil {
		accumulatedResult = processNode(declaredValueNode, treeData, currentNamespace, callGraph, metadata)
	}

	declaredVariableNode := declaratorNode.ChildByFieldName("name")
	if declaredVariableNode != nil {
		declaredVariableNamespace := currentNamespace + namespaceSeparator + declaredVariableNode.Content(treeData)
		callGraph.recordProperties(declaredVariableNode, declaredValueNode, accumulatedResult, treeData, currentNamespace, callGraph.scopeOf(metadata), true)

		for _, immediateAssignment := range accumulatedResult.ImmediateAssignments {
			callGraph.assignmentGraph.addAssignment(
				declaredVariableNamespace, declaredVariableNode,
				immediateAssignment.Namespace, nil,
			)
		}
	}

	return newProcessorResult()
}

// chainRoot follows the object field of a chain of member nodes to the
// first node that is not a member, as client for client.chat.completions or
// the call OpenAI() for OpenAI().chat.completions. A node that is not a
// member is its own root.
func chainRoot(node *sitter.Node, memberType, objectField string) *sitter.Node {
	for depth := 0; node != nil && node.Type() == memberType && depth <= maxMemberExpressionDepth; depth++ {
		node = node.ChildByFieldName(objectField)
	}
	return node
}

// resolveIdentifier resolves a name through the scope chain. It reports
// false for a name that the scope chain does not bind, and returns the name
// in the current namespace.
func resolveIdentifier(identifier string, currentNamespace string, callGraph *CallGraph) (string, bool) {
	if assignmentNode, found := searchSymbolInScopeChain(identifier, currentNamespace, callGraph); found {
		return assignmentNode.Namespace, true
	}
	return currentNamespace + namespaceSeparator + identifier, false
}

// processFunctionBody processes the body of a function in namespace. The
// body of an arrow function can be one expression, as in (k) => parseInt(k),
// and the expression is then a call of its own. A function in a method is
// no method, so its body is not inside the class.
func processFunctionBody(function *sitter.Node, treeData []byte, namespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	body := function.ChildByFieldName("body")
	if body == nil {
		return newProcessorResult()
	}

	metadata = callGraph.enterFunction(function, treeData, namespace, metadata)
	metadata.insideFunction = true
	metadata.insideClass = false
	return processNode(body, treeData, namespace, callGraph, metadata)
}

// unwrap returns the node that gives the value of node, as fn for the
// sequence in (0, fn)().
func (cg *CallGraph) unwrap(node *sitter.Node) *sitter.Node {
	transparent := cg.profile.transparent
	for depth := 0; node != nil && node.NamedChildCount() > 0 && depth <= maxMemberExpressionDepth; depth++ {
		position, ok := transparent[node.Type()]
		if !ok {
			break
		}
		if position == lastChild {
			node = node.NamedChild(int(node.NamedChildCount()) - 1)
			continue
		}
		node = node.NamedChild(0)
	}
	return node
}

// objectLiteralProcessor processes each member of an object literal or a
// dictionary one time, as skipResultsProcessor does, and gives the
// properties of the object. A pair with a plain key gives a property with
// the values of its value. A shorthand reads the name, and a spread of a
// name copies the properties that the name holds. A computed key and a
// method give no property. The object gives no value.
func objectLiteralProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	result := newProcessorResult()
	if node == nil {
		return result
	}
	shape := callGraph.profile.objects[node.Type()]
	var properties []CallArgument
	add := func(property ...CallArgument) {
		properties = append(properties, property[:min(len(property), maxArgumentProperties-len(properties))]...)
	}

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
			if name, ok := callGraph.profile.propertyName(shape, shape.key.of(member), treeData); ok && value != nil {
				add(callGraph.property(name, value, valueResult, treeData, currentNamespace, callGraph.scopeOf(metadata)))
			}
			return memberResult
		case shape.shorthand:
			add(callGraph.shorthandProperty(member, treeData, currentNamespace, callGraph.scopeOf(metadata)))
		case shape.spread:
			if spread := callGraph.unwrap(member.NamedChild(0)); spread != nil && spread.Type() == "identifier" {
				add(callGraph.locals.propertiesOf(spread.Content(treeData), callGraph.scopeOf(metadata))...)
			}
		}
		return processNode(member, treeData, currentNamespace, callGraph, metadata)
	})

	result.Properties = properties
	return result
}

// property makes the property of a key and its value. A value that is an
// object gives its properties, one level less deep.
func (cg *CallGraph) property(name string, value *sitter.Node, result processorResult, treeData []byte, currentNamespace, scope string) CallArgument {
	property := cg.assignmentGraph.argumentOf(cg.valuesOf(value, result, treeData, currentNamespace, scope))
	property.Name = name
	property.Properties = withinDepth(cg.propertiesOf(value, result, treeData, scope), maxPropertyDepth-1)
	return property
}

// shorthandProperty makes the property of a shorthand, as modulusLength in
// { modulusLength }, from the binding of the name. A name with no binding
// gives a property with no value, and adds no node.
func (cg *CallGraph) shorthandProperty(shorthand *sitter.Node, treeData []byte, currentNamespace, scope string) CallArgument {
	name := shorthand.Content(treeData)
	property := CallArgument{Name: name, Values: []ArgumentValue{}}
	if binding, ok := searchSymbolInScopeChain(name, currentNamespace, cg); ok {
		property.Values = cg.assignmentGraph.argumentOf(cg.assignmentGraph.resolve(binding.Namespace)).Values
	}
	property.Properties = withinDepth(cg.locals.propertiesOf(name, scope), maxPropertyDepth-1)
	return property
}

// propertiesOf returns the properties of an expression and the result of
// its processor: the properties of an object literal, or the properties
// that a local name holds.
func (cg *CallGraph) propertiesOf(expression *sitter.Node, result processorResult, treeData []byte, scope string) []CallArgument {
	if result.Properties != nil {
		return result.Properties
	}
	if expression = cg.unwrap(expression); expression != nil && expression.Type() == "identifier" {
		return cg.locals.propertiesOf(expression.Content(treeData), scope)
	}
	return nil
}

// recordProperties records the properties of the value of a declaration
// or an assignment under the name, so that an argument that is the name
// reads them. Each other name of the left side, as in a destructuring or
// a tuple, is declared, so that it hides an object of an outer scope. A
// declaration writes the key of its scope. An assignment that does not
// declare writes the key of the name that the scope chain holds.
func (cg *CallGraph) recordProperties(left, value *sitter.Node, result processorResult, treeData []byte, currentNamespace, scope string, declares bool) {
	if left == nil || !cg.profile.overlayScopes {
		return
	}
	properties := cg.propertiesOf(value, result, treeData, scope)
	if left.Type() != "identifier" || properties == nil {
		if declares {
			for _, name := range declaredNames(left) {
				cg.declareLocal(name, treeData, currentNamespace, scope)
			}
		}
		return
	}
	key := scope + namespaceSeparator + left.Content(treeData)
	if !declares {
		if existing, ok := cg.locals.local(left.Content(treeData), scope); ok {
			key = existing.Namespace
		}
	}
	cg.overlay().record(key, left, properties)
}

// withinDepth returns the properties with at most levels of nesting. It
// returns the same slice when the properties are within the depth.
func withinDepth(properties []CallArgument, levels int) []CallArgument {
	if propertyDepth(properties) <= levels {
		return properties
	}
	if levels <= 0 {
		return nil
	}
	trimmed := make([]CallArgument, len(properties))
	for i, property := range properties {
		property.Properties = withinDepth(property.Properties, levels-1)
		trimmed[i] = property
	}
	return trimmed
}

// propertyDepth returns the levels of nesting of the properties.
func propertyDepth(properties []CallArgument) int {
	if len(properties) == 0 {
		return 0
	}
	depth := 0
	for _, property := range properties {
		depth = max(depth, propertyDepth(property.Properties))
	}
	return depth + 1
}
