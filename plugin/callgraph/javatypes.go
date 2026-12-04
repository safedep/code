package callgraph

import (
	"slices"
	"strings"

	"github.com/safedep/code/fileindex"
	"github.com/safedep/code/pkg/ts"
	sitter "github.com/smacker/go-tree-sitter"
)

// declaredTypes holds the declared types of the names of a Java file. A key
// is the namespace of the call graph that declares the name and the name,
// as A.java//A//run//g for a local of the method run and A.java//A//g for
// a field of the class A. A lookup walks the namespace chain, so a local
// hides a field. Only the receiver types of calls read the table, so no
// edge changes.
//
// Every declaration of a name has an entry, so it hides an outer name. A
// declaration with no class type, as var, int or Cipher[], marks the entry
// unknown, and the entry gives no type. Block scope is not modelled: two
// declarations of one name in one method, or in two overloads of it, share
// the entry, and a local of a block answers together with the outer name it
// hides for some uses only. The parameters and the fields of an anonymous
// class, and the parameters of a lambda, go to the namespace that runs
// them, as locals.
//
// Known uncovered cases: a field of a superclass and a field of another
// object, as other.g, give no type. A class of a wildcard import keeps its
// simple name.
type declaredTypes struct {
	entries map[string]*declaredType

	// names holds each declared name, so a call on any other name costs
	// one lookup. typeParameters holds the keys of the type parameters of
	// the classes and the methods, as A.java//A//T, and typeParameterNames
	// their names.
	names              map[string]bool
	typeParameters     map[string]bool
	typeParameterNames map[string]bool

	// classes caches the namespace of each written class type. Only an
	// import changes the name, so the namespace does not depend on the
	// scope, unless the name is a type parameter.
	classes map[string]string

	// full marks a table past maxOverlayNodes entries. A declaration past
	// the limit is lost, so an outer name could answer for it. From then on
	// the table gives no type. A call before the limit keeps its types.
	full bool
}

// declaredType is the entry of a name. scoped marks a declaration that
// reaches a part of its namespace only, as a local of a block or a
// parameter of a lambda.
type declaredType struct {
	types   []string
	unknown bool
	field   bool
	scoped  bool
}

// declaration tells how far a declaration reaches.
type declaration struct {
	field  bool
	scoped bool
}

var (
	parameterDeclaration      = declaration{}
	fieldDeclaration          = declaration{field: true}
	localDeclaration          = declaration{scoped: true}
	anonymousFieldDeclaration = declaration{field: true, scoped: true}
)

func (cg *CallGraph) declaredTypes() *declaredTypes {
	if cg.types == nil {
		cg.types = &declaredTypes{
			entries:            make(map[string]*declaredType),
			names:              make(map[string]bool),
			typeParameters:     make(map[string]bool),
			typeParameterNames: make(map[string]bool),
			classes:            make(map[string]string),
		}
	}
	return cg.types
}

// recordType adds a declaration of a name in namespace. A nil typeNode, or
// a type that is no class type, marks the entry unknown. Past
// maxLocalValues types the entry is unknown too: it is a limit of the
// model and records nothing.
func (cg *CallGraph) recordType(namespace string, nameNode, typeNode *sitter.Node, d declaration, treeData []byte) {
	if nameNode == nil || nameNode.Type() != "identifier" {
		return
	}
	t := cg.declaredTypes()
	if t.full {
		return
	}
	typ := ""
	if typeNode != nil {
		typ = cg.javaTypeNamespace(typeNode, namespace, treeData)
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
		entry = &declaredType{}
		t.entries[key] = entry
		t.names[name] = true
	}
	entry.field = entry.field || d.field
	entry.scoped = entry.scoped || d.scoped
	switch {
	case typ == "" || len(entry.types) >= maxLocalValues && !slices.Contains(entry.types, typ):
		entry.unknown = true
	case !slices.Contains(entry.types, typ):
		entry.types = append(entry.types, typ)
	}
}

// receiverTypes returns the declared types of the object of a call: a
// name, or a field of this, as g in g.initialize(2048) or this.g in
// this.g.initialize(2048). A local of a block gives the types of the outer
// name it hides too, since a use can sit outside the block.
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
	accept := func(entry *declaredType) bool { return entry.field || !fieldOnly }
	entry, namespace, ok := nearest(t.entries, name, currentNamespace, accept)
	if !ok {
		return nil
	}
	unknown, types := entry.unknown, entry.types
	if end := strings.LastIndex(namespace, namespaceSeparator); entry.scoped && end >= 0 {
		if outer, _, ok := nearest(t.entries, name, namespace[:end], accept); ok {
			unknown = unknown || outer.unknown
			types = unionTypes(types, outer.types)
		}
	}
	if unknown || len(types) == 0 {
		return nil
	}
	return slices.Clip(types)
}

// nearest returns the value of name in namespace, or in the nearest
// namespace around it, that accept takes, and that namespace. It builds
// the keys in one buffer.
func nearest[V any](values map[string]V, name, namespace string, accept func(V) bool) (V, string, bool) {
	var keyArray [256]byte
	for {
		key := append(append(append(keyArray[:0], namespace...), namespaceSeparator...), name...)
		if value, ok := values[string(key)]; ok && accept(value) {
			return value, namespace, true
		}
		end := strings.LastIndex(namespace, namespaceSeparator)
		if end < 0 {
			var none V
			return none, "", false
		}
		namespace = namespace[:end]
	}
}

func unionTypes(a, b []string) []string {
	out := a
	for _, item := range b {
		if !slices.Contains(out, item) {
			out = append(slices.Clip(out), item)
		}
	}
	return out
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
	_, _, ok := nearest(t.typeParameters, name, namespace, func(declared bool) bool { return declared })
	return ok
}

// javaTypeNamespace returns the namespace of a declared class type, as
// java//security//KeyPairGenerator for KeyPairGenerator when the file
// imports it, or java//util//List for List<String>. A class that the file
// does not import keeps its name as written. var, a type parameter, a
// primitive type and an array type give none.
func (cg *CallGraph) javaTypeNamespace(typeNode *sitter.Node, namespace string, treeData []byte) string {
	if typeNode.Type() == "generic_type" && typeNode.NamedChildCount() > 0 {
		typeNode = typeNode.NamedChild(0)
	}
	var written string
	switch typeNode.Type() {
	case "type_identifier":
		written = typeNode.Content(treeData)
		if written == "var" || cg.types.typeParameter(written, namespace) {
			return ""
		}
	case "scoped_type_identifier":
		written = typeNode.Content(treeData)
	default:
		return ""
	}
	t := cg.declaredTypes()
	if class, ok := t.classes[written]; ok {
		return class
	}
	class := cg.qualifiedTypeNamespace(strings.ReplaceAll(fileindex.WithoutTypeArguments(written), ".", namespaceSeparator), namespace)
	t.classes[written] = class
	return class
}

// qualifiedTypeNamespace gives the first name of a qualified type the
// namespace of its import. Any other name, as a class of the file, keeps
// the name as written, so the order of the classes does not matter.
func (cg *CallGraph) qualifiedTypeNamespace(qualified, namespace string) string {
	root, rest, qualifiedName := strings.Cut(qualified, namespaceSeparator)
	binding, ok := searchSymbolInScopeChain(root, namespace, cg)
	if !ok {
		return qualified
	}
	targets := cg.assignmentGraph.resolve(binding.Namespace)
	if len(targets) != 1 || !cg.imported(targets[0].Namespace) {
		return qualified
	}
	if !qualifiedName {
		return targets[0].Namespace
	}
	return targets[0].Namespace + namespaceSeparator + rest
}

// recordParameterTypes adds the parameters of a method, a constructor, a
// record or a lambda, whose body runs in namespace. A variable arity
// parameter is an array, so it has no class type.
func (cg *CallGraph) recordParameterTypes(namespace string, declaration *sitter.Node, d declaration, treeData []byte) {
	parameters := declaration.ChildByFieldName("parameters")
	if parameters == nil {
		return
	}
	for _, parameter := range ts.NamedChildren(parameters) {
		switch parameter.Type() {
		case "formal_parameter":
			cg.recordType(namespace, parameter.ChildByFieldName("name"), declaredClass(parameter, parameter.ChildByFieldName("type")), d, treeData)
		case "spread_parameter":
			for _, declarator := range ts.NamedChildren(parameter) {
				if declarator.Type() == "variable_declarator" {
					cg.recordType(namespace, declarator.ChildByFieldName("name"), nil, d, treeData)
				}
			}
		}
	}
}

// recordDeclaratorTypes adds each name of a local variable or a field
// declaration, as g and h in KeyPairGenerator g, h.
func (cg *CallGraph) recordDeclaratorTypes(namespace string, declaration *sitter.Node, d declaration, treeData []byte) {
	typeNode := declaration.ChildByFieldName("type")
	for _, declarator := range ts.NamedChildren(declaration) {
		if declarator.Type() == "variable_declarator" {
			cg.recordType(namespace, declarator.ChildByFieldName("name"), declaredClass(declarator, typeNode), d, treeData)
		}
	}
}

// declaredClass returns the type of a declarator, or nil when the
// declarator adds dimensions, as in Cipher c[].
func declaredClass(declarator, typeNode *sitter.Node) *sitter.Node {
	if declarator.ChildByFieldName("dimensions") != nil {
		return nil
	}
	return typeNode
}

// javaClassProcessor records the type parameters, the fields and the
// record components of a class before it processes the class, so a method
// that the class declares before a field reads the type of the field.
func javaClassProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	if name := node.ChildByFieldName("name"); name != nil {
		classNamespace := currentNamespace + namespaceSeparator + name.Content(treeData)
		callGraph.recordTypeParameters(classNamespace, node, treeData)
		callGraph.recordParameterTypes(classNamespace, node, fieldDeclaration, treeData)
		callGraph.recordFieldTypes(classNamespace, node.ChildByFieldName("body"), fieldDeclaration, treeData)
	}
	return classDefinitionProcessor(node, treeData, currentNamespace, callGraph, metadata)
}

// recordFieldTypes adds the fields of a class body. The fields of an enum
// follow its constants.
func (cg *CallGraph) recordFieldTypes(classNamespace string, body *sitter.Node, d declaration, treeData []byte) {
	if body == nil {
		return
	}
	for _, member := range ts.NamedChildren(body) {
		switch member.Type() {
		case "field_declaration", "constant_declaration":
			cg.recordDeclaratorTypes(classNamespace, member, d, treeData)
		case "enum_body_declarations":
			cg.recordFieldTypes(classNamespace, member, d, treeData)
		}
	}
}

// javaDeclarationProcessor records the names that a node declares for a
// part of its namespace, as the variable of an enhanced for, a catch
// parameter, a resource, the parameters of a lambda and the variable of a
// pattern. It processes the children as emptyProcessor does.
func javaDeclarationProcessor(node *sitter.Node, treeData []byte, currentNamespace string, callGraph *CallGraph, metadata processorMetadata) processorResult {
	if node == nil {
		return newProcessorResult()
	}
	callGraph.recordLocalTypes(currentNamespace, node, treeData)
	return emptyProcessor(node, treeData, currentNamespace, callGraph, metadata)
}

func (cg *CallGraph) recordLocalTypes(namespace string, node *sitter.Node, treeData []byte) {
	switch node.Type() {
	case "enhanced_for_statement", "resource":
		cg.recordType(namespace, node.ChildByFieldName("name"), declaredClass(node, node.ChildByFieldName("type")), localDeclaration, treeData)
	case "catch_formal_parameter":
		cg.recordType(namespace, node.ChildByFieldName("name"), declaredClass(node, catchType(node)), localDeclaration, treeData)
	case "instanceof_expression":
		cg.recordType(namespace, node.ChildByFieldName("name"), node.ChildByFieldName("right"), localDeclaration, treeData)
	case "type_pattern", "record_pattern_component":
		if count := int(node.NamedChildCount()); count >= 2 {
			cg.recordType(namespace, node.NamedChild(count-1), node.NamedChild(count-2), localDeclaration, treeData)
		}
	case "lambda_expression":
		parameters := node.ChildByFieldName("parameters")
		if parameters != nil && parameters.Type() == "formal_parameters" {
			cg.recordParameterTypes(namespace, node, localDeclaration, treeData)
			return
		}
		for _, name := range declaredNames(parameters) {
			cg.recordType(namespace, name, nil, localDeclaration, treeData)
		}
	}
}

// catchType returns the type of a catch parameter with one type. A union
// of types, as IOException | RuntimeException, gives nil.
func catchType(parameter *sitter.Node) *sitter.Node {
	for _, child := range ts.NamedChildren(parameter) {
		if child.Type() == "catch_type" && child.NamedChildCount() == 1 {
			return child.NamedChild(0)
		}
	}
	return nil
}
