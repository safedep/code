package callgraph

import (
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
	// overlay uses it, so the edges do not change. In a class body,
	// classParent is the scope that a method chains to: a method does not
	// see the names of its class body.
	scope       scopeID
	classParent scopeID
	inClass     bool
}

// enterFunction returns the metadata of the body of a function: a new
// overlay scope, with the parameters declared in it.
func (cg *CallGraph) enterFunction(function *sitter.Node, treeData []byte, currentNamespace string, metadata processorMetadata) processorMetadata {
	if cg.locals == nil {
		return metadata
	}
	parent := metadata.scope
	if metadata.inClass {
		parent = metadata.classParent
	}
	metadata.scope = cg.locals.newScope(parent, currentNamespace)
	metadata.inClass = false
	cg.declareParameters(function, treeData, currentNamespace, metadata.scope)
	return metadata
}

// enterClass returns the metadata of the body of a class: a new overlay
// scope that the methods of the class do not chain to.
func (cg *CallGraph) enterClass(classNamespace string, metadata processorMetadata) processorMetadata {
	if cg.locals == nil {
		return metadata
	}
	if !metadata.inClass {
		metadata.classParent = metadata.scope
	}
	metadata.scope = cg.locals.newScope(metadata.scope, classNamespace)
	metadata.inClass = true
	return metadata
}

type processorResult struct {
	ImmediateAssignments []*assignmentNode

	// object is the object literal or the dictionary that the node is. A
	// parent gives it on only when its value is the object, as for
	// parentheses.
	object *object

	// operands are the operands of a choice and their results, as the
	// branches of a ternary or the sides of ||. valuesOf reads each operand
	// as it reads an argument. A parent gives them on as it gives object.
	operands []operand
}

// operand is an operand of a choice and the result of its processor.
type operand struct {
	node   *sitter.Node
	result processorResult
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

// addOperand adds the result of an operand of a choice, and keeps the
// operand for valuesOf.
func (pr *processorResult) addOperand(node *sitter.Node, result processorResult) {
	pr.addResults(result)
	pr.operands = append(pr.operands, operand{node: node, result: result})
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

	// A transparent node gives the results of its value child alone, as 'md5'
	// for (0, 'md5').
	value := callGraph.valueChild(node)
	for i := 0; i < int(node.ChildCount()); i++ {
		if callGraph.stopped() {
			break
		}
		child := node.Child(i)
		result := process(child, treeData, currentNamespace, callGraph, childMetadata)
		switch {
		case value != nil && child.Equal(value):
			childrenResults.addResults(result)
			childrenResults.object = result.object
			childrenResults.operands = result.operands
		case value == nil:
			childrenResults.addResults(result)
			if callGraph.profile.passesValue(node) {
				childrenResults.operands = result.operands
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
	scope := metadata.scope
	for _, name := range declaredNames(callGraph.profile.declarations[node.Type()].of(node)) {
		callGraph.declareLocal(name, treeData, currentNamespace, scope)
		callGraph.unknownLocalWrite(name, treeData, currentNamespace, scope)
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
	processChildren(classBody, treeData, classNamespace, callGraph, callGraph.enterClass(classNamespace, metadata))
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

	// A write in a function to a name of an outer namespace, as a field in
	// Java, stays in the namespace of the function in the assignment graph.
	outer := callGraph.outerBinding(callGraph.writtenName(leftNode, treeData), leftNode.Type() == "identifier", treeData, currentNamespace, metadata.scope)
	operator := node.ChildByFieldName("operator")
	compound := operator != nil && operator.Type() != "="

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
	switch {
	case outer != "" && compound:
		callGraph.nameWrites().unknown[outer] = true
	case outer != "":
		callGraph.joinWrite(outer, rightNode, result, treeData, currentNamespace, metadata.scope)
	}
	switch {
	case leftNode.Type() == "identifier":
		// A compound assignment, as n *= 2 in Java, computes the new value.
		for _, assigneeNode := range assigneeNodes {
			callGraph.recordWrite(assigneeNode.Namespace, metadata.scope, rightNode, result, treeData, currentNamespace)
			if compound {
				callGraph.nameWrites().unknown[assigneeNode.Namespace] = true
			}
		}
	case callGraph.writtenName(leftNode, treeData) == nil:
		// A destructuring or a tuple, as [m] = list or k, j = load(),
		// writes values that the file cannot know.
		for _, name := range declaredNames(leftNode) {
			callGraph.unknownLocalWrite(name, treeData, currentNamespace, metadata.scope)
		}
	}
	mode := assigns
	if callGraph.profile.assignmentDeclares {
		mode = declaresLocal
	}
	callGraph.recordProperties(leftNode, rightNode, result, treeData, currentNamespace, metadata.scope, mode)
	for _, assigneeNode := range assigneeNodes {
		for _, immediateAssignment := range result.ImmediateAssignments {
			callGraph.assignmentGraph.addAssignment(assigneeNode.Namespace, nil, immediateAssignment.Namespace, nil)
		}
	}

	return newProcessorResult()
}

// ternaryExpressionProcessor gives the values of both branches. The
// condition gives no value. It takes no depth step, unlike processOperands,
// so a chain of nested ternaries in generated code keeps its calls past
// maxProcessingDepth.
func ternaryExpressionProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}

	processNode(node.ChildByFieldName("condition"), treeData, currentNamespace, callGraph, metadata)

	result := newProcessorResult()
	consequence, alternative := node.ChildByFieldName("consequence"), node.ChildByFieldName("alternative")
	result.addOperand(consequence, processNode(consequence, treeData, currentNamespace, callGraph, metadata))
	result.addOperand(alternative, processNode(alternative, treeData, currentNamespace, callGraph, metadata))
	return result
}

// binaryExpressionProcessor gives the values of both operands of a choice,
// as a || b. Any other operator processes its children as emptyProcessor
// does, and computedValues gives its value.
func binaryExpressionProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	if operator := node.ChildByFieldName("operator"); operator == nil || !callGraph.profile.choices[operator.Type()] {
		return emptyProcessor(node, treeData, currentNamespace, callGraph, metadata)
	}
	return processOperands(node, treeData, currentNamespace, callGraph, metadata, noCondition)
}

// noCondition tells processOperands that a choice has no condition.
const noCondition = -1

// processOperands processes the children of a choice as emptyProcessor
// does, and gives the values of its operands, the named children. The
// operand at the index condition gives no value.
func processOperands(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata, condition int) processorResult {
	var operands []operand
	processChildrenWith(node, treeData, currentNamespace, callGraph, metadata, func(child *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
		result := processNode(child, treeData, currentNamespace, callGraph, metadata)
		if child.IsNamed() && !callGraph.profile.ignored[child.Type()] {
			operands = append(operands, operand{node: child, result: result})
		}
		return result
	})

	result := newProcessorResult()
	for i, o := range operands {
		if i != condition {
			result.addOperand(o.node, o.result)
		}
	}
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

		scope := metadata.scope
		argument := callGraph.assignmentGraph.argumentOf(callGraph.valuesOf(valueNode, childProcessorResult, treeData, currentNamespace, scope))
		argument.Name = name
		argument.Properties = callGraph.attach(callGraph.objectOf(valueNode, childProcessorResult, treeData, scope), childNode, currentNamespace)
		result = append(result, argument)
	}

	return result
}

// valuesOf returns the terminal values of an argument, a property or a
// field from its expression and the result of its processor. An operator
// that gives the value of its operand, as +bits, gives the values of the
// operand. A qualified name of the profile gives the value of
// qualifiedValues. An operator that computes a new value gives the value of
// computedValues. A local name that the overlay holds gives the values of
// the overlay, and a name of the assignment graph the values of
// boundValues. A choice gives the values of each operand, as the operand
// gives them in an argument, and gives no value when one operand gives
// none: a choice with a branch of unknown value can take that branch.
func (cg *CallGraph) valuesOf(expression *sitter.Node, result processorResult, treeData []byte, currentNamespace string, scope scopeID) []*assignmentNode {
	expression = cg.unwrap(expression)
	for depth := 0; expression != nil && cg.profile.passesValue(expression) && depth <= maxMemberExpressionDepth; depth++ {
		expression = cg.unwrap(expression.NamedChild(int(expression.NamedChildCount()) - 1))
	}
	if values, ok := cg.qualifiedValues(expression, treeData, currentNamespace); ok {
		return values
	}
	if values, ok := cg.computedValues(expression, treeData); ok {
		return values
	}
	if values, ok := cg.localValues(expression, treeData, currentNamespace, scope); ok {
		return values
	}
	if values, ok := cg.boundValues(expression, treeData, currentNamespace, scope); ok {
		return values
	}
	values := []*assignmentNode{}
	if result.operands != nil {
		for _, o := range result.operands {
			operandValues := cg.valuesOf(o.node, o.result, treeData, currentNamespace, scope)
			if len(operandValues) == 0 {
				return []*assignmentNode{}
			}
			values = append(values, operandValues...)
			if len(values) > maxArgumentValues {
				break
			}
		}
		return values
	}
	for _, node := range result.ImmediateAssignments {
		terminals, ok := cg.operandValues(node, currentNamespace, scope)
		if !ok {
			terminals = cg.assignmentGraph.terminals(node)
		}
		// Past maxArgumentValues an argument gives no value, so the copy
		// stops one value after it.
		values = append(values, terminals[:min(len(terminals), maxArgumentValues+1-len(values))]...)
		if len(values) > maxArgumentValues {
			break
		}
	}
	return values
}

// operandValues returns the overlay values of an operand of an expression
// that is a local name, as bits in bits * 2. The assignment graph gives
// such a name as a node of the function with no value, as a.go//main//bits.
func (cg *CallGraph) operandValues(node *assignmentNode, currentNamespace string, scope scopeID) ([]*assignmentNode, bool) {
	o := cg.locals
	if o == nil || !cg.profile.localValues || node.kind != "identifier" || len(node.AssignedTo) > 0 {
		return nil, false
	}
	name, ok := strings.CutPrefix(node.Namespace, currentNamespace+namespaceSeparator)
	if !ok || strings.Contains(name, namespaceSeparator) {
		return nil, false
	}
	local, ok := o.local(name, scope)
	if !ok || len(local.AssignedTo) == 0 || o.saturated[local.Namespace] {
		return nil, false
	}
	return o.graph.resolve(local.Namespace), true
}

// qualifiedValues returns the values of a qualified name of the profile. The
// name gives these values in an argument only, so an assignment and a
// receiver keep the names of the assignment graph.
func (cg *CallGraph) qualifiedValues(expression *sitter.Node, treeData []byte, currentNamespace string) ([]*assignmentNode, bool) {
	qualified := cg.profile.qualifiedValues
	if qualified == nil {
		return nil, false
	}
	names, ok := qualified(expression, treeData, currentNamespace, cg)
	if !ok {
		return nil, false
	}
	values := make([]*assignmentNode, len(names))
	for i, name := range names {
		values[i] = cg.assignmentGraph.valueNode(name)
	}
	return values, true
}

// computedValues returns the values of an expression that computes a new
// value from its operands, which the file cannot know. A minus on a number
// literal gives the negative literal, as -1. Any other unary operator that
// changes the value, as !x, ~x, ^x, -x or <-ch, a binary operator, as
// 1024 * 2, 1 << 11 or "sha" + "1", a string with an interpolation, as
// `md${n}`, an opaque node of the profile, as sizes[1], and a function, as
// () => 7, give no value. It reports false for any other expression,
// and for an operator that gives the value of an operand: a unary +, the &
// and * of Go, and the ||, && and ?? of JavaScript.
func (cg *CallGraph) computedValues(expression *sitter.Node, treeData []byte) ([]*assignmentNode, bool) {
	if expression == nil {
		return nil, false
	}
	p := cg.profile
	switch nodeType := expression.Type(); {
	case p.passesValue(expression):
		return nil, false
	case p.unary[nodeType] && expression.ChildCount() > 0 && expression.NamedChildCount() > 0:
		if expression.Child(0).Type() == "-" {
			operand := cg.unwrap(expression.NamedChild(int(expression.NamedChildCount()) - 1))
			if text := operand.Content(treeData); p.literals[operand.Type()] && text != "" && (text[0] == '.' || text[0] >= '0' && text[0] <= '9') {
				return []*assignmentNode{newAssignmentGraphNode("-"+text, operand)}, true
			}
		}
		return []*assignmentNode{}, true
	case p.binary[nodeType]:
		if operator := expression.ChildByFieldName("operator"); operator != nil && p.choices[operator.Type()] {
			return nil, false
		}
		return []*assignmentNode{}, true
	case p.strings.literals[nodeType] && p.interpolated(expression), p.opaque[nodeType], p.functionLiterals[nodeType]:
		return []*assignmentNode{}, true
	}
	return nil, false
}

// passesValue reports that node is a unary operator that gives the value of
// its operand: a unary +, and the & and * of Go. Such an operator gives on
// the operands of a choice, as +(flag ? 1024 : 2048).
func (p *languageProfile) passesValue(node *sitter.Node) bool {
	if !p.unary[node.Type()] || node.ChildCount() == 0 || node.NamedChildCount() == 0 {
		return false
	}
	switch node.Child(0).Type() {
	case "+", "&", "*":
		return true
	}
	return false
}

// interpolated reports that a string literal holds an interpolation.
func (p *languageProfile) interpolated(literal *sitter.Node) bool {
	if len(p.strings.interpolations) == 0 {
		return false
	}
	for i := range int(literal.NamedChildCount()) {
		if p.strings.interpolations[literal.NamedChild(i).Type()] {
			return true
		}
	}
	return false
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
		callGraph.recordProperties(declaredVariableNode, declaredValueNode, accumulatedResult, treeData, currentNamespace, metadata.scope, declarationModeOf(declaratorNode))
		callGraph.recordWrite(declaredVariableNamespace, metadata.scope, declaredValueNode, accumulatedResult, treeData, currentNamespace)
		if declaredValueNode != nil && callGraph.hidesOuterBinding(declaredVariableNode.Content(treeData), currentNamespace) && nestedDeclaration(declaratorNode.Parent()) {
			callGraph.nameWrites().nested[declaredVariableNamespace] = true
		}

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
	for depth := 0; node != nil && depth <= maxMemberExpressionDepth; depth++ {
		value := cg.valueChild(node)
		if value == nil {
			break
		}
		node = value
	}
	return node
}

// valueChild returns the named child that gives the value of a transparent
// node, or nil for any other node. A comment gives no value, as in
// (x /* why */).
func (cg *CallGraph) valueChild(node *sitter.Node) *sitter.Node {
	position, ok := cg.profile.transparent[node.Type()]
	if !ok {
		return nil
	}
	count := int(node.NamedChildCount())
	for i := range count {
		index := i
		if position == lastChild {
			index = count - 1 - i
		}
		if child := node.NamedChild(index); !cg.profile.ignored[child.Type()] {
			return child
		}
	}
	return nil
}
