package indexer

import (
	"strings"
	"testing"

	"github.com/safedep/code/core"
	"github.com/safedep/code/fileindex"
	"github.com/stretchr/testify/assert"
)

func TestFileIndexGo(t *testing.T) {
	source := strings.Join([]string{
		"package shop",
		"import \"example.com/shop/store\"",
		"type Saver interface { io.Writer; Save(k string) error }",
		"type Cart struct { Base; *store.Store; items, tags []string; db *store.DB }",
		"type ID = store.ID",
		"func New(name string, opts ...Option) (*Cart, error) { return nil, nil }",
		"func (c *Cart) Add(a, b int) {",
		"  var s Saver = c",
		"  d, err := New(\"x\")",
		"  e := &store.DB{}",
		"  f := new(Cart)",
		"  g := s.(*Cart)",
		"  h := store.Open()",
		"  i, j := 1, 2",
		"  k := c.Add",
		"  run(c.Add, k, f)",
		"}",
		"func Apply[T Saver, U any](t T, u U) { b := NewBox[int](1) }",
		"func Pair() (_ *store.DB, ok, done bool) { _, x := New(\"y\"); return nil, x == nil, true }",
	}, "\n") + "\n"
	ix := indexSource(t, core.LanguageCodeGo, "shop.go", source)

	assert.Equal(t, "shop", ix.Package)
	t.Run("a named type is a class and an interface is an interface", func(t *testing.T) {
		assert.Equal(t, fileindex.DefInterface, definitionOf(t, ix, "shop.go//Saver").Kind)
		assert.Equal(t, fileindex.DefClass, definitionOf(t, ix, "shop.go//Cart").Kind)
		assert.Equal(t, fileindex.DefClass, definitionOf(t, ix, "shop.go//ID").Kind)
	})
	t.Run("an embedded type is a base and a named field has its type", func(t *testing.T) {
		cart := classOf(t, ix, "shop.go//Cart")
		assert.Equal(t, []string{"Base", "store.Store"}, cart.Bases)
		assert.Equal(t, []fileindex.Typed{{Name: "db", Type: "store.DB"}}, cart.Fields)
		assert.Equal(t, []string{"io.Writer"}, classOf(t, ix, "shop.go//Saver").Bases)
		assert.Equal(t, []fileindex.Signature{{Name: "Save", Arity: 1}}, classOf(t, ix, "shop.go//Saver").Abstract)
		assert.Equal(t, []string{"store.ID"}, classOf(t, ix, "shop.go//ID").Bases)
	})
	t.Run("a function has its signature", func(t *testing.T) {
		def := definitionOf(t, ix, "shop.go//New")
		assert.Equal(t, 2, def.Arity)
		assert.True(t, def.Variadic)
		assert.Equal(t, "Cart", def.Returns)
		assert.Equal(t, []string{"Cart", ""}, def.Results, "a result of a predeclared type has no name")
	})
	t.Run("a method has its receiver first and its typed locals", func(t *testing.T) {
		def := definitionOf(t, ix, "shop.go//Cart//Add")
		assert.Equal(t, "shop.go//Cart", def.Parent)
		assert.Equal(t, []fileindex.Typed{{Name: "c", Type: "Cart"}}, def.Params)
		assert.Equal(t, 2, def.Arity)
		assert.Equal(t, []fileindex.Typed{
			{Name: "s", Type: "Saver"},
			{Name: "d", Type: "New", Result: true},
			{Name: "err", Type: "New", Result: true, Index: 1},
			{Name: "e", Type: "store.DB"},
			{Name: "f", Type: "Cart"},
			{Name: "g", Type: "Cart"},
			{Name: "h", Type: "store.Open", Result: true},
		}, def.Locals)
	})
	t.Run("each result has its position and the blank name binds none", func(t *testing.T) {
		def := definitionOf(t, ix, "shop.go//Pair")
		assert.Equal(t, "store.DB", def.Returns)
		assert.Equal(t, []string{"store.DB", "", ""}, def.Results)
		assert.Equal(t, []fileindex.Typed{{Name: "x", Type: "New", Result: true, Index: 1}}, def.Locals)
	})
	t.Run("a type parameter stands for its constraint", func(t *testing.T) {
		def := definitionOf(t, ix, "shop.go//Apply")
		assert.Equal(t, []fileindex.Typed{{Name: "t", Type: "Saver"}}, def.Params)
		assert.Equal(t, []fileindex.Typed{{Name: "b", Type: "NewBox", Result: true}}, def.Locals)
	})
	t.Run("a method value is a reference and a typed value is none", func(t *testing.T) {
		var texts []string
		for _, ref := range ix.References {
			texts = append(texts, ref.Text)
		}
		assert.Equal(t, []string{"c.Add", "c.Add"}, texts)
	})
	t.Run("a struct literal of an imported type adds no call", func(t *testing.T) {
		for _, call := range ix.Calls {
			assert.NotEqual(t, "DB", call.Method, call.Callee)
		}
	})
	t.Run("a call has its arguments", func(t *testing.T) {
		for _, call := range ix.Calls {
			if call.Callee == "run" {
				assert.Len(t, call.Args, 3)
			}
		}
	})
}

func TestFileIndexGoValues(t *testing.T) {
	source := strings.Join([]string{
		"package shop",
		"import (",
		"  \"errors\"",
		"  \"example.com/shop/store\"",
		")",
		"type Node struct { Data, kind string; *Base }",
		"const ( Max, Min = 1, iota; Next )",
		"var ErrNoRows = errors.New(\"no rows\")",
		"var n, m int",
		"var Default = &Node{}",
		"var Handler = func() {}",
		"var Hook = store.Hook()",
		"var Run = run",
		"var Open = store.Open",
		"var Fn func()",
		"var Conv = store.HandlerFunc(run)",
		"var _ = run",
		"func run() { use(ErrNoRows, Max, Run) }",
	}, "\n") + "\n"
	ix := indexSource(t, core.LanguageCodeGo, "shop.go", source)

	tests := []struct {
		key    string
		kind   fileindex.DefKind
		data   bool
		values []string
	}{
		{key: "shop.go//Node//Data", kind: fileindex.DefField, data: true},
		{key: "shop.go//Node//kind", kind: fileindex.DefField, data: true},
		{key: "shop.go//Max", kind: fileindex.DefConstant},
		{key: "shop.go//Min", kind: fileindex.DefConstant},
		{key: "shop.go//Next", kind: fileindex.DefConstant},
		{key: "shop.go//ErrNoRows", kind: fileindex.DefVariable, data: true},
		{key: "shop.go//n", kind: fileindex.DefVariable, data: true},
		{key: "shop.go//m", kind: fileindex.DefVariable, data: true},
		{key: "shop.go//Default", kind: fileindex.DefVariable, data: true},
		{key: "shop.go//Handler", kind: fileindex.DefVariable},
		{key: "shop.go//Hook", kind: fileindex.DefVariable},
		{key: "shop.go//Run", kind: fileindex.DefVariable, values: []string{"shop.go//run"}},
		{key: "shop.go//Open", kind: fileindex.DefVariable, values: []string{"example.com//shop//store//Open"}},
		{key: "shop.go//Fn", kind: fileindex.DefVariable},
		{key: "shop.go//Conv", kind: fileindex.DefVariable},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			def := definitionOf(t, ix, tt.key)
			assert.Equal(t, tt.kind, def.Kind)
			assert.Equal(t, tt.data, def.Data)
			assert.Equal(t, tt.values, def.Values)
		})
	}
	t.Run("a field is no method of its class and the embedded type is a base", func(t *testing.T) {
		node := classOf(t, ix, "shop.go//Node")
		assert.Empty(t, node.Methods)
		assert.Equal(t, []string{"Base"}, node.Bases)
		assert.Equal(t, "shop.go//Node", definitionOf(t, ix, "shop.go//Node//Data").Parent)
	})
	t.Run("a read of data is no reference and a read of a function value is one", func(t *testing.T) {
		var texts []string
		for _, ref := range ix.References {
			texts = append(texts, ref.Text)
		}
		assert.Equal(t, []string{"run", "store.Open", "run", "run", "Run"}, texts)
	})
}
