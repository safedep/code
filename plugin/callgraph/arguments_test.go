package callgraph

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	callgraphv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/code/callgraph/v1"
	"github.com/safedep/code/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// argumentsOf returns the arguments of the one call whose callee ends in
// the name.
func argumentsOf(t *testing.T, cg *CallGraph, callee string) []CallArgument {
	t.Helper()
	var found []CallReference
	for _, node := range cg.Nodes {
		for _, ref := range node.CallsTo {
			if ref.CalleeNamespace == callee || strings.HasSuffix(ref.CalleeNamespace, namespaceSeparator+callee) {
				found = append(found, ref)
			}
		}
	}
	require.Len(t, found, 1, "calls of %s", callee)
	return found[0].Arguments
}

func literalValue(value string) ArgumentValue { return ArgumentValue{Namespace: value, Literal: true} }

func TestKeywordArgumentHasANameAndOnlyItsValue(t *testing.T) {
	const rsaImport = "from cryptography.hazmat.primitives.asymmetric import rsa, ec\n"
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
		callee   string
		want     []CallArgument
	}{
		{
			name:     "python keywords",
			language: pythonLanguage(t),
			file:     "a.py",
			source:   rsaImport + "rsa.generate_private_key(public_exponent=65537, key_size=3072)\n",
			callee:   "generate_private_key",
			want: []CallArgument{
				{Name: "public_exponent", Values: []ArgumentValue{literalValue("65537")}},
				{Name: "key_size", Values: []ArgumentValue{literalValue("3072")}},
			},
		},
		{
			name:     "python positional then keyword with a local name",
			language: pythonLanguage(t),
			file:     "a.py",
			source:   rsaImport + "bits = 4096\nrsa.generate_private_key(65537, key_size=bits)\n",
			callee:   "generate_private_key",
			want: []CallArgument{
				{Values: []ArgumentValue{literalValue("65537")}},
				{Name: "key_size", Values: []ArgumentValue{literalValue("4096")}},
			},
		},
		{
			name:     "python keyword whose name the file also binds",
			language: pythonLanguage(t),
			file:     "a.py",
			source:   rsaImport + "key_size = 1024\nrsa.generate_private_key(key_size=2048)\n",
			callee:   "generate_private_key",
			want: []CallArgument{
				{Name: "key_size", Values: []ArgumentValue{literalValue("2048")}},
			},
		},
		{
			name:     "python keyword with a call of an import",
			language: pythonLanguage(t),
			file:     "a.py",
			source:   rsaImport + "ec.generate_private_key(curve=ec.SECP256R1())\n",
			callee:   "ec//generate_private_key",
			want: []CallArgument{
				{Name: "curve", Values: []ArgumentValue{{Namespace: "cryptography//hazmat//primitives//asymmetric//ec//SECP256R1"}}},
			},
		},
		{
			name:     "kotlin named argument",
			language: kotlinLanguage(t),
			file:     "a.kt",
			source:   "import javax.crypto.Cipher\nfun f() {\n  Cipher.getInstance(transformation = \"AES/ECB/PKCS5Padding\")\n}\n",
			callee:   "getInstance",
			want: []CallArgument{
				{Name: "transformation", Values: []ArgumentValue{literalValue(`"AES/ECB/PKCS5Padding"`)}},
			},
		},
		{
			name:     "kotlin positional name is no keyword",
			language: kotlinLanguage(t),
			file:     "a.kt",
			source:   "import javax.crypto.Cipher\nfun f() {\n  val t = \"AES/GCM/NoPadding\"\n  Cipher.getInstance(t)\n}\n",
			callee:   "getInstance",
			want: []CallArgument{
				{Values: []ArgumentValue{literalValue(`"AES/GCM/NoPadding"`)}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			assert.Equal(t, tc.want, argumentsOf(t, cg, tc.callee))
		})
	}
}

func TestKeywordNameIsNoNodeOfTheAssignmentGraph(t *testing.T) {
	cg := buildAndClose(t, pythonLanguage(t), "a.py", "import hashlib\nhashlib.new(name=\"md5\")\n")

	assert.NotContains(t, cg.assignmentGraph.Assignments, "a.py//name")
}

func TestCommentInArgumentsTakesNoIndex(t *testing.T) {
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
		callee   string
		count    int
		index    int
		want     ArgumentValue
	}{
		{
			name:     "python",
			language: pythonLanguage(t),
			file:     "a.py",
			source:   "import hashlib\nhashlib.pbkdf2_hmac(\n    # the hash\n    \"sha1\",\n    b\"pw\", b\"salt\", 1000)\n",
			callee:   "pbkdf2_hmac",
			count:    4,
			index:    3,
			want:     literalValue("1000"),
		},
		{
			name:     "javascript",
			language: javascriptLanguage(t),
			file:     "a.js",
			source:   "const crypto = require('crypto');\ncrypto.pbkdf2Sync('p', /* salt */ 's', 1000, 32, 'sha1');\n",
			callee:   "pbkdf2Sync",
			count:    5,
			index:    4,
			want:     literalValue("'sha1'"),
		},
		{
			name:     "go",
			language: goLanguage(t),
			file:     "a.go",
			source:   "package main\n\nimport (\n\t\"crypto/rand\"\n\t\"crypto/rsa\"\n)\n\nfunc main() {\n\trsa.GenerateKey(\n\t\t// reader\n\t\trand.Reader,\n\t\t2048)\n}\n",
			callee:   "GenerateKey",
			count:    2,
			index:    1,
			want:     literalValue("2048"),
		},
		{
			name:     "java",
			language: javaLanguage(t),
			file:     "C.java",
			source:   "import javax.crypto.spec.PBEKeySpec;\nclass C { void f() { new PBEKeySpec(null, /* salt */ null, 1000, 256); } }\n",
			callee:   "PBEKeySpec",
			count:    4,
			index:    3,
			want:     literalValue("256"),
		},
		{
			name:     "kotlin",
			language: kotlinLanguage(t),
			file:     "a.kt",
			source:   "import javax.crypto.spec.PBEKeySpec\nfun f() {\n  PBEKeySpec(null, /* salt */ null, 1000, 256)\n}\n",
			callee:   "PBEKeySpec",
			count:    4,
			index:    3,
			want:     literalValue("256"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			args := argumentsOf(t, cg, tc.callee)
			require.Len(t, args, tc.count)
			assert.Equal(t, []ArgumentValue{tc.want}, args[tc.index].Values)
		})
	}
}

func TestFindArgument(t *testing.T) {
	positional := CallArgument{Values: []ArgumentValue{literalValue("65537")}}
	keySize := CallArgument{Name: "key_size", Values: []ArgumentValue{literalValue("2048")}}
	exponent := CallArgument{Name: "public_exponent", Values: []ArgumentValue{literalValue("65537")}}
	cases := []struct {
		name      string
		arguments []CallArgument
		index     int
		key       string
		want      CallArgument
		found     bool
	}{
		{name: "by index", arguments: []CallArgument{positional, keySize}, index: 0, want: positional, found: true},
		{name: "by name", arguments: []CallArgument{positional, keySize}, index: -1, key: "key_size", want: keySize, found: true},
		{name: "name wins over index", arguments: []CallArgument{exponent, keySize}, index: 1, key: "public_exponent", want: exponent, found: true},
		{name: "index when the name is absent", arguments: []CallArgument{positional, keySize}, index: 0, key: "public_exponent", want: positional, found: true},
		{name: "a named argument is no positional argument", arguments: []CallArgument{positional, keySize}, index: 1},
		{name: "negative index reads by name only", arguments: []CallArgument{positional}, index: -1, key: "key_size"},
		{name: "index past the end", arguments: []CallArgument{positional}, index: 1},
		{name: "no arguments", index: 0, key: "key_size"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, found := FindArgument(tc.arguments, tc.index, tc.key)
			assert.Equal(t, tc.found, found)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestArgumentNameJSON(t *testing.T) {
	arguments := []CallArgument{
		{Values: []ArgumentValue{literalValue("65537")}},
		{Name: "key_size", Values: []ArgumentValue{literalValue("2048")}},
	}
	data, err := json.Marshal(arguments)
	require.NoError(t, err)

	var fields []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.Len(t, fields, 2)
	assert.NotContains(t, fields[0], "Name", "a positional argument has no Name key")
	assert.Contains(t, fields[1], "Name")

	var decoded []CallArgument
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, arguments, decoded)
}

func TestIndexConstraintMatchesAKeywordAtItsWrittenPlace(t *testing.T) {
	source := "from cryptography.hazmat.primitives.asymmetric import rsa\nrsa.generate_private_key(65537, key_size=1024)\n"
	cg := buildAndClose(t, pythonLanguage(t), "a.py", source)

	signature := callSignature("rsa.weak", core.LanguageCodePython, MatchAny, "cryptography.hazmat.primitives.asymmetric.rsa.generate_private_key")
	signature.Languages[string(core.LanguageCodePython)].Conditions[0].Args = []*callgraphv1.Signature_LanguageMatcher_SignatureCondition_Argument{
		{Index: 1, Values: []string{"1024"}},
	}
	matcher, err := NewSignatureMatcher([]*callgraphv1.Signature{signature})
	require.NoError(t, err)

	results, err := matcher.MatchSignatures(cg)
	require.NoError(t, err)
	require.Len(t, results, 1)
	evidences := results[0].MatchedConditions[0].Evidences
	require.Len(t, evidences, 1)
	assert.Equal(t, CallCall, evidences[0].Kind)
	arg, found := FindArgument(evidences[0].Arguments, 1, "key_size")
	require.True(t, found)
	assert.Equal(t, []ArgumentValue{literalValue("1024")}, arg.Values)
}

func goFile(imports, body string) string {
	return "package main\n\nimport (\n" + imports + ")\n\n" + body
}

func TestGoArgumentGivesTheImportedCallOrName(t *testing.T) {
	const cryptoImports = "\t\"crypto\"\n\t\"crypto/ecdsa\"\n\t\"crypto/elliptic\"\n\t\"crypto/hmac\"\n\t\"crypto/rand\"\n\t\"crypto/rsa\"\n\t\"crypto/sha256\"\n\t\"fmt\"\n\t\"net/http\"\n\t\"strings\"\n\n\t\"golang.org/x/crypto/bcrypt\"\n"
	value := func(namespace string) CallArgument {
		return CallArgument{Values: []ArgumentValue{{Namespace: namespace}}}
	}
	cases := []struct {
		name    string
		imports string
		body    string
		callee  string
		want    []CallArgument
	}{
		{
			name:   "call and name of an import",
			body:   "func main() {\n\tecdsa.GenerateKey(elliptic.P256(), rand.Reader)\n}\n",
			callee: "ecdsa//GenerateKey",
			want:   []CallArgument{value("crypto//elliptic//P256"), value("crypto//rand//Reader")},
		},
		{
			name:   "function of an import as a value",
			body:   "func sign(key []byte) {\n\thmac.New(sha256.New, key)\n}\n",
			callee: "hmac//New",
			want:   []CallArgument{value("crypto//sha256//New"), value("a.go//sign//key")},
		},
		{
			name:   "constant of an import",
			body:   "func hash(p []byte) {\n\tbcrypt.GenerateFromPassword(p, bcrypt.DefaultCost)\n}\n",
			callee: "GenerateFromPassword",
			want:   []CallArgument{value("a.go//hash//p"), value("golang.org//x//crypto//bcrypt//DefaultCost")},
		},
		{
			name:   "names of two imports among locals",
			body:   "func sign(k *rsa.PrivateKey, d []byte) {\n\trsa.SignPKCS1v15(rand.Reader, k, crypto.SHA1, d)\n}\n",
			callee: "SignPKCS1v15",
			want:   []CallArgument{value("crypto//rand//Reader"), value("a.go//sign//k"), value("crypto//SHA1"), value("a.go//sign//d")},
		},
		{
			name:    "aliased import",
			imports: "\tec \"crypto/elliptic\"\n\t\"crypto/ecdsa\"\n\t\"crypto/rand\"\n",
			body:    "func main() {\n\tecdsa.GenerateKey(ec.P384(), rand.Reader)\n}\n",
			callee:  "ecdsa//GenerateKey",
			want:    []CallArgument{value("crypto//elliptic//P384"), value("crypto//rand//Reader")},
		},
		{
			name:   "member of a variable of an import",
			body:   "func main() {\n\tfmt.Println(http.DefaultClient.Timeout)\n}\n",
			callee: "fmt//Println",
			want:   []CallArgument{value("net//http//DefaultClient//Timeout")},
		},
		{
			name:   "call of an import in a call of an import",
			body:   "func main(s string) {\n\tfmt.Println(strings.ToUpper(strings.TrimSpace(s)))\n}\n",
			callee: "fmt//Println",
			want:   []CallArgument{value("strings//ToUpper")},
		},
		{
			name:   "member of a call of an import",
			body:   "func main() {\n\tfmt.Println(elliptic.P256().Params().BitSize)\n}\n",
			callee: "fmt//Println",
			want:   []CallArgument{{Values: []ArgumentValue{}}},
		},
		{
			name:   "member of a local name",
			body:   "func show(local http.Request) {\n\tfmt.Println(local.Method)\n}\n",
			callee: "fmt//Println",
			want:   []CallArgument{value("a.go//show//local")},
		},
		{
			name:   "call of a local function",
			body:   "func helper() int { return 1 }\n\nfunc main() {\n\tfmt.Println(helper())\n}\n",
			callee: "fmt//Println",
			want:   []CallArgument{{Values: []ArgumentValue{}}},
		},
		{
			name:   "parenthesized member of an import",
			body:   "func main() {\n\tfmt.Println((http.DefaultClient).Timeout)\n}\n",
			callee: "fmt//Println",
			want:   []CallArgument{value("net//http//DefaultClient//Timeout")},
		},
		{
			name:   "parenthesized call of an import",
			body:   "func main() {\n\tfmt.Println((elliptic.P256()))\n}\n",
			callee: "fmt//Println",
			want:   []CallArgument{value("crypto//elliptic//P256")},
		},
		{
			name:    "chain past the member depth limit",
			imports: "\t\"fmt\"\n\n\t\"example.com/gen\"\n",
			body:    "func main() {\n\tfmt.Println(gen.a1.a2.a3.a4.a5.a6.a7.a8.a9.a10.a11.a12)\n}\n",
			callee:  "fmt//Println",
			want:    []CallArgument{{Values: []ArgumentValue{}}},
		},
		{
			name:    "member of an index of a call of an import",
			imports: "\t\"fmt\"\n\n\t\"example.com/gen\"\n",
			body:    "func main() {\n\tfmt.Println(gen.F()[0].X)\n}\n",
			callee:  "fmt//Println",
			want:    []CallArgument{{Values: []ArgumentValue{}}},
		},
		{
			name:    "generic call of an import",
			imports: "\t\"fmt\"\n\n\t\"example.com/gen\"\n",
			body:    "func main(x int) {\n\tfmt.Println(gen.F[int](x))\n}\n",
			callee:  "fmt//Println",
			want:    []CallArgument{value("example.com//gen//F")},
		},
		{
			// A consumer cannot tell a conversion to an imported type from a
			// call of an imported function.
			name:    "conversion to an imported type",
			imports: "\t\"fmt\"\n\t\"time\"\n",
			body:    "func main(x int) {\n\tfmt.Println(time.Duration(x))\n}\n",
			callee:  "fmt//Println",
			want:    []CallArgument{value("time//Duration")},
		},
		{
			name:   "method value of a variable of an import",
			body:   "func main() {\n\tfmt.Println(http.DefaultClient.Do)\n}\n",
			callee: "fmt//Println",
			want:   []CallArgument{value("net//http//DefaultClient//Do")},
		},
		{
			name:    "cgo call and name",
			imports: "\t\"C\"\n\t\"fmt\"\n",
			body:    "func main(n int) {\n\tfmt.Println(C.malloc(n), C.EOF)\n}\n",
			callee:  "fmt//Println",
			want:    []CallArgument{value("C//malloc"), value("C//EOF")},
		},
		{
			// A dot import binds no name, so its call and its name give no
			// import value. This is a known gap.
			name:    "dot import",
			imports: "\t. \"crypto/sha256\"\n\t\"fmt\"\n",
			body:    "func main() {\n\tfmt.Println(New(), Size)\n}\n",
			callee:  "fmt//Println",
			want:    []CallArgument{{Values: []ArgumentValue{}}, value("a.go//main//Size")},
		},
		{
			name:    "product of a literal and a constant of an import gives no value",
			imports: "\t\"time\"\n",
			body:    "func main() {\n\ttime.Sleep(5 * time.Second)\n}\n",
			callee:  "time//Sleep",
			want:    []CallArgument{{Values: []ArgumentValue{}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			imports := tc.imports
			if imports == "" {
				imports = cryptoImports
			}
			cg := buildAndClose(t, goLanguage(t), "a.go", goFile(imports, tc.body))
			assert.Equal(t, tc.want, argumentsOf(t, cg, tc.callee))
		})
	}
}

func TestGoValueOfACallAddsNoEdge(t *testing.T) {
	source := goFile("\t\"crypto/elliptic\"\n\t\"fmt\"\n\t\"strings\"\n",
		"func main(s string) {\n\tfmt.Println(strings.ToUpper(strings.TrimSpace(s)), elliptic.P256().Params().BitSize)\n}\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", source)

	assert.Equal(t, []string{
		"strings//TrimSpace",
		"strings//ToUpper",
		"crypto//elliptic//P256",
		"crypto//elliptic//P256//Params",
		"fmt//Println",
	}, calleesOf(cg, "a.go//main"))
	assert.Empty(t, cg.Unresolved())
}

func TestGoFuncLiteralArgumentHasNoValue(t *testing.T) {
	source := goFile("\t\"crypto/md5\"\n\t\"testing\"\n",
		"func TestHash(t *testing.T) {\n\tt.Run(\"x\", func(t *testing.T) { h := md5.New(); use(h) })\n}\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", source)

	args := argumentsOf(t, cg, "t//Run")
	require.Len(t, args, 2)
	assert.Empty(t, args[1].Values)
	assert.Equal(t, []string{"crypto//md5//New", "a.go//TestHash//use", "a.go//TestHash//t//Run"}, calleesOf(cg, "a.go//TestHash"))
}

func TestGoLocalNameGivesItsValue(t *testing.T) {
	const imports = "\t\"crypto/ecdsa\"\n\t\"crypto/elliptic\"\n\t\"crypto/rand\"\n\t\"crypto/rsa\"\n"
	value := func(namespace string) []ArgumentValue { return []ArgumentValue{{Namespace: namespace}} }
	literal := func(text string) []ArgumentValue { return []ArgumentValue{literalValue(text)} }
	cases := []struct {
		name   string
		body   string
		callee string
		index  int
		want   []ArgumentValue
	}{
		{name: "short declaration", body: "func main() {\n\tbits := 1024\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("1024")},
		{name: "var with a value", body: "func main() {\n\tvar b = 4096\n\trsa.GenerateKey(rand.Reader, b)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("4096")},
		{name: "var with a type", body: "func main() {\n\tvar b int = 512\n\trsa.GenerateKey(rand.Reader, b)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("512")},
		{name: "file constant", body: "const keyBits = 2048\n\nfunc main() {\n\trsa.GenerateKey(rand.Reader, keyBits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("2048")},
		{name: "file variable", body: "var defaultBits = 3072\n\nfunc main() {\n\trsa.GenerateKey(rand.Reader, defaultBits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("3072")},
		{name: "constant after its use", body: "func main() {\n\trsa.GenerateKey(rand.Reader, keyBits)\n}\n\nconst keyBits = 2048\n", callee: "rsa//GenerateKey", index: 1, want: literal("2048")},
		{name: "constant of an import after its use", body: "func main() {\n\tecdsa.GenerateKey(curve, rand.Reader)\n}\n\nvar curve = elliptic.P521\n", callee: "ecdsa//GenerateKey", index: 0, want: value("crypto//elliptic//P521")},
		{name: "constant group", body: "const (\n\tsmall = 1024\n\tlarge = 4096\n)\n\nfunc main() {\n\trsa.GenerateKey(rand.Reader, large)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("4096")},
		{name: "call of an import", body: "func main() {\n\tcurve := elliptic.P384()\n\tecdsa.GenerateKey(curve, rand.Reader)\n}\n", callee: "ecdsa//GenerateKey", index: 0, want: value("crypto//elliptic//P384")},
		{name: "two names and two values", body: "func main() {\n\ta, b := 1, 2048\n\trsa.GenerateKey(rand.Reader, b)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("2048")},
		{name: "two names and one call", body: "func main() {\n\tk, err := rsa.GenerateKey(rand.Reader, 2048)\n\tecdsa.GenerateKey(k, err)\n}\n", callee: "ecdsa//GenerateKey", index: 0, want: value("a.go//main//k")},
		{name: "name of a name", body: "func main() {\n\ta := 2048\n\tb := a\n\trsa.GenerateKey(rand.Reader, b)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("2048")},
		{name: "two writes", body: "func main() {\n\tbits := 1024\n\tbits = 4096\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: []ArgumentValue{literalValue("1024"), literalValue("4096")}},
		{name: "assignment with an operator", body: "func main() {\n\tbits := 1024\n\tbits += 1024\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//main//bits")},
		{name: "parameter", body: "func gen(bits int) {\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//gen//bits")},
		{name: "cycle", body: "func main() {\n\tx := y\n\ty := x\n\trsa.GenerateKey(rand.Reader, x)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//main//y")},
		{name: "method", body: "type G struct{}\n\nfunc (g G) gen() {\n\tbits := 2048\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("2048")},
		{name: "name of another function", body: "func a() {\n\tbits := 1024\n\t_ = bits\n}\n\nfunc b(bits int) {\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//b//bits")},
		{name: "parameter hides a file constant", body: "const bits = 2048\n\nfunc param(bits int) {\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//bits")},
		{name: "negation of a local", body: "func main() {\n\tok := true\n\tbad := !ok\n\trsa.GenerateKey(rand.Reader, bad)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//main//bad")},
		{name: "receive from a channel", body: "func main(ch chan int) {\n\tbits := <-ch\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//main//bits")},
		{name: "address of a local", body: "func main() {\n\tbits := 2048\n\trsa.GenerateKey(rand.Reader, &bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//main//bits")},
		{name: "write to a parameter stays in its function", body: "const bits = 2048\n\nfunc param(bits int) {\n\tbits = 5\n}\n\nfunc main() {\n\trsa.GenerateKey(rand.Reader, bits)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("2048")},
		{name: "named result hides a file constant", body: "const bits = 2048\n\nfunc gen() (bits int) {\n\trsa.GenerateKey(rand.Reader, bits)\n\treturn\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//bits")},
		{name: "parameter of a called literal hides a file constant", body: "const bits = 2048\n\nfunc main() {\n\tgo func(bits int) { rsa.GenerateKey(rand.Reader, bits) }(1)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//bits")},
		{name: "type switch name hides a file variable", body: "var key = 2048\n\nfunc f(x any) {\n\tswitch key := x.(type) {\n\tdefault:\n\t\trsa.GenerateKey(rand.Reader, key)\n\t}\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//key")},
		{name: "receive name hides a file variable", body: "var v = 2048\n\nfunc f(ch chan int) {\n\tselect {\n\tcase v := <-ch:\n\t\trsa.GenerateKey(rand.Reader, v)\n\t}\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//v")},
		{name: "constant spec with two names", body: "const X, Y = 1024, \"y\"\n\nfunc main() {\n\trsa.GenerateKey(rand.Reader, X)\n}\n", callee: "rsa//GenerateKey", index: 1, want: literal("1024")},
		{name: "write that reads the name", body: "func main() {\n\tn := 1024\n\tn = n * 2\n\trsa.GenerateKey(rand.Reader, n)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//main//n")},
		{name: "copy before a later write", body: "func main() {\n\tn := 1024\n\tn = n * 2\n\tm := n\n\tn = 7\n\trsa.GenerateKey(rand.Reader, m)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//main//n")},
		{name: "swap", body: "func main() {\n\ta := 1\n\tb := 2\n\ta, b = b, a\n\trsa.GenerateKey(rand.Reader, a)\n}\n", callee: "rsa//GenerateKey", index: 1, want: []ArgumentValue{literalValue("1"), literalValue("2")}},
		{name: "name through an expression", body: "func main() {\n\tbits := 2048\n\tsize := bits * 2\n\trsa.GenerateKey(rand.Reader, size)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//main//size")},
		{name: "name through an expression in a method", body: "type G struct{}\n\nfunc (g G) gen() {\n\tbits := 2048\n\tsize := bits + 0\n\trsa.GenerateKey(rand.Reader, size)\n}\n", callee: "rsa//GenerateKey", index: 1, want: value("a.go//G//gen//size")},
		{name: "name through an expression in a function literal", body: "func main() {\n\tgo func() {\n\t\tbits := 2048\n\t\trsa.GenerateKey(rand.Reader, bits*1)\n\t}()\n}\n", callee: "rsa//GenerateKey", index: 1, want: []ArgumentValue{}},
		{name: "call and literal in one declaration", body: "func main() {\n\tc, b := elliptic.P256(), 2048\n\tecdsa.GenerateKey(c, b)\n}\n", callee: "ecdsa//GenerateKey", index: 0, want: value("crypto//elliptic//P256")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, goLanguage(t), "a.go", goFile(imports, tc.body))
			args := argumentsOf(t, cg, tc.callee)
			require.Greater(t, len(args), tc.index)
			assert.Equal(t, tc.want, args[tc.index].Values)
		})
	}
}

func TestGoLocalNameChangesNoCallee(t *testing.T) {
	source := goFile("\t\"net/http\"\n", "func main() {\n\tclient := http.DefaultClient\n\tclient.Do(nil)\n}\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", source)

	assert.Equal(t, []string{"a.go//main//client//Do"}, calleesOf(cg, "a.go//main"))
	assert.Nil(t, cg.locals, "the build drops the overlay")
}

func TestGoLocalValuesStopAtTheirLimit(t *testing.T) {
	var source strings.Builder
	source.WriteString("package main\n\nimport \"fmt\"\n\nfunc main() {\n")
	for i := range 30000 {
		fmt.Fprintf(&source, "\tx%d := %d\n", i, i)
	}
	source.WriteString("\tfmt.Println(x0, x29999)\n}\n")

	cg := buildAndClose(t, goLanguage(t), "big.go", source.String())

	require.Equal(t, []TruncationKind{TruncationLocalValues}, truncationKinds(cg))
	assert.Positive(t, cg.Truncations()[0].Line)
	assert.True(t, strings.HasPrefix(cg.Truncations()[0].Namespace, "big.go//main//x"), "the record names the namespace of the call graph, not the overlay key: %s", cg.Truncations()[0].Namespace)
	args := argumentsOf(t, cg, "fmt//Println")
	require.Len(t, args, 2)
	assert.Equal(t, []ArgumentValue{{Namespace: "big.go//main//x0"}}, args[0].Values, "past the limit the overlay gives no value")
	assert.Equal(t, []ArgumentValue{{Namespace: "big.go//main//x29999"}}, args[1].Values, "a name past the limit keeps the value of today")
}

func TestGoOverlayPastItsLimitGivesNoWrongValue(t *testing.T) {
	var source strings.Builder
	source.WriteString("package main\n\nimport (\n\t\"crypto/rand\"\n\t\"fmt\"\n)\n\nconst bits = 2048\n\nfunc main() {\n")
	for i := range 21000 {
		fmt.Fprintf(&source, "\tx%d := %d\n", i, i)
	}
	source.WriteString("}\n\nfunc g(rand cfg) {\n\tbits := 1024\n\tfmt.Println(bits, rand.Reader)\n}\n")

	cg := buildAndClose(t, goLanguage(t), "big.go", source.String())

	args := argumentsOf(t, cg, "fmt//Println")
	require.Len(t, args, 2)
	assert.Equal(t, []ArgumentValue{{Namespace: "big.go//bits"}}, args[0].Values)
	assert.Empty(t, args[1].Values, "a name that may hide an import gives no import value")
}

func TestGoValuesOfANameStopAtTheirCap(t *testing.T) {
	var source strings.Builder
	source.WriteString("package main\n\nimport \"fmt\"\n\nfunc main() {\n\tx := 0\n")
	for i := range maxLocalValues + 4 {
		fmt.Fprintf(&source, "\tx = %d\n", i+1)
	}
	source.WriteString("\tfmt.Println(x)\n}\n")

	cg := buildAndClose(t, goLanguage(t), "a.go", source.String())

	assert.Empty(t, cg.Truncations(), "the limit of the model records nothing")
	assert.Equal(t, []ArgumentValue{{Namespace: "a.go//main//x"}}, argumentsOf(t, cg, "fmt//Println")[0].Values, "a name with too many values gives the value of today")
}

func TestArgumentWithTooManyValuesGivesNone(t *testing.T) {
	var source strings.Builder
	source.WriteString("x = 0\n")
	for i := range maxArgumentValues + 4 {
		fmt.Fprintf(&source, "x = %d\n", i+1)
	}
	source.WriteString("print(x)\n")

	cg := buildAndClose(t, pythonLanguage(t), "a.py", source.String())

	assert.Empty(t, argumentsOf(t, cg, "print")[0].Values)
	assert.Empty(t, cg.Truncations(), "the limit of the model records nothing")
}

func TestTruncationKindKeepsEdges(t *testing.T) {
	for _, kind := range []TruncationKind{TruncationNodes, TruncationAssignmentNodes, TruncationDepth, TruncationMemberDepth, TruncationAttributeDepth, TruncationPolymorphic, TruncationDFSResults, TruncationDeadline} {
		assert.False(t, kind.KeepsEdges(), kind)
	}
	assert.True(t, TruncationLocalValues.KeepsEdges())
}

func TestGoLocalThatHidesAnImportGivesNoImportValue(t *testing.T) {
	const imports = "\t\"crypto/rand\"\n\t\"crypto/tls\"\n\t\"fmt\"\n"
	cases := []struct {
		name string
		body string
		want []ArgumentValue
	}{
		{name: "parameter", body: "func f(rand cfg) {\n\tfmt.Println(rand.Reader)\n}\n", want: []ArgumentValue{}},
		{name: "parameter as the argument", body: "func f(rand cfg) {\n\tfmt.Println(rand)\n}\n", want: []ArgumentValue{}},
		{name: "short declaration", body: "func f() {\n\ttls := cfg{}\n\tfmt.Println(tls.MinVersion)\n}\n", want: []ArgumentValue{}},
		{name: "range", body: "func f(cs []cfg) {\n\tfor _, tls := range cs {\n\t\tfmt.Println(tls.MinVersion)\n\t}\n}\n", want: []ArgumentValue{}},
		{name: "receiver", body: "func (rand R) f() {\n\tfmt.Println(rand.Reader)\n}\n", want: []ArgumentValue{}},
		{name: "parameter of a function literal", body: "func f() {\n\tg(func(rand cfg) { fmt.Println(rand.Reader) })\n}\n", want: []ArgumentValue{}},
		{name: "call of a parameter", body: "func f(rand func() int) {\n\tfmt.Println(rand())\n}\n", want: []ArgumentValue{}},
		{name: "local with a value", body: "func f() {\n\trand := 5\n\tfmt.Println(rand)\n}\n", want: []ArgumentValue{literalValue("5")}},
		{name: "file-level function literal", body: "var h = func(rand cfg) {}\n\nfunc f() {\n\tfmt.Println(rand.Reader)\n}\n", want: []ArgumentValue{{Namespace: "crypto//rand//Reader"}}},
		{name: "use before the local", body: "func f() {\n\tfmt.Println(rand.Reader)\n\trand := 1\n\t_ = rand\n}\n", want: []ArgumentValue{{Namespace: "crypto//rand//Reader"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, goLanguage(t), "a.go", goFile(imports, tc.body))
			args := argumentsOf(t, cg, "fmt//Println")
			require.Len(t, args, 1)
			assert.Equal(t, tc.want, args[0].Values)
		})
	}
}

func TestGoLocalThatHidesAnImportKeepsItsCallee(t *testing.T) {
	source := goFile("\t\"crypto/rand\"\n\t\"fmt\"\n", "func f(rand func() int) {\n\tfmt.Println(rand())\n}\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", source)

	assert.Equal(t, []string{"rand", "fmt//Println"}, calleesOf(cg, "a.go//f"), "the edge of a call keeps the import as today")
}

func property(name string, values ...ArgumentValue) CallArgument {
	if values == nil {
		values = []ArgumentValue{}
	}
	return CallArgument{Name: name, Values: values}
}

func TestObjectArgumentHasProperties(t *testing.T) {
	const jsImports = "const crypto = require('crypto');\nconst jwt = require('jsonwebtoken');\n"
	const tsImports = "import * as crypto from 'crypto';\n"
	const pyImports = "import jwt\n"
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
		callee   string
		index    int
		want     []CallArgument
	}{
		{
			name: "object literal", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.generateKeyPairSync('rsa', { modulusLength: 2048 });\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("2048"))},
		},
		{
			name: "object in parentheses before a comment", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.generateKeyPairSync('rsa', ({ modulusLength: 1024 } /* key size */));\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("1024"))},
		},
		{
			name: "object in parentheses after a comment", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.generateKeyPairSync('rsa', (/* key size */ { modulusLength: 1024 }));\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("1024"))},
		},
		{
			name: "object in parentheses between two comments", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.generateKeyPairSync('rsa', (/* a */ { modulusLength: 1024 } /* b */));\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("1024"))},
		},
		{
			name: "object at the end of a sequence before a comment", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.generateKeyPairSync('rsa', (0, { modulusLength: 1024 } /* key size */));\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("1024"))},
		},
		{
			name: "object in a variable with a nested object", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "const opts = { modulusLength: 1024, publicKeyEncoding: { type: 'spki' } };\ncrypto.generateKeyPairSync('rsa', opts);\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{
				property("modulusLength", literalValue("1024")),
				{Name: "publicKeyEncoding", Values: []ArgumentValue{}, Properties: []CallArgument{property("type", literalValue("'spki'"))}},
			},
		},
		{
			name: "property with a name", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "const bits = 4096;\ncrypto.generateKeyPairSync('rsa', { modulusLength: bits });\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("4096"))},
		},
		{
			name: "property that holds an object in a variable", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "const enc = { type: 'spki' };\ncrypto.generateKeyPairSync('rsa', { publicKeyEncoding: enc });\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{
				{Name: "publicKeyEncoding", Values: []ArgumentValue{{Namespace: "a.js//enc"}}, Properties: []CallArgument{property("type", literalValue("'spki'"))}},
			},
		},
		{
			name: "shorthand and spread", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "const opts = { publicExponent: 3 };\nconst modulusLength = 512;\ncrypto.generateKeyPairSync('rsa', { modulusLength, ...opts });\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("512")), property("publicExponent", literalValue("3"))},
		},
		{
			name: "options of a call with three arguments", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "jwt.sign({}, 'k', { algorithm: 'HS256', expiresIn: '1h' });\n",
			callee: "sign", index: 2,
			want: []CallArgument{property("algorithm", literalValue("'HS256'")), property("expiresIn", literalValue("'1h'"))},
		},
		{
			name: "empty object", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "jwt.sign({}, 'k', { algorithm: 'HS256' });\n",
			callee: "sign", index: 0,
			want: []CallArgument{},
		},
		{
			name: "last duplicate key wins", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.createHash({ a: 1, b: 2, a: 3 });\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("a", literalValue("3")), property("b", literalValue("2"))},
		},
		{
			name: "property after a spread replaces it", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "const base = { x: 0, y: 1 };\ncrypto.createHash({ ...base, x: 1 });\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("x", literalValue("1")), property("y", literalValue("1"))},
		},
		{
			name: "shorthand after a spread replaces it", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "const a = { x: 1, y: 2 };\nconst x = 3;\ncrypto.createHash({ ...a, x });\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("x", literalValue("3")), property("y", literalValue("2"))},
		},
		{
			name: "python spread between keys", language: pythonLanguage(t), file: "a.py",
			source: pyImports + "base = {'typ': 'JWT'}\njwt.encode({'a': 1, **base, 'typ': 'X'})\n",
			callee: "jwt//encode", index: 0,
			want: []CallArgument{property("a", literalValue("1")), property("typ", literalValue("'X'"))},
		},
		{
			name: "python keys with an escape or of bytes", language: pythonLanguage(t), file: "a.py",
			source: pyImports + "jwt.encode({'esc\\n': 6, b'by': 7, 'ok': 1, 0x10: 2})\n",
			callee: "jwt//encode", index: 0,
			want: []CallArgument{property("ok", literalValue("1")), property("16", literalValue("2"))},
		},
		{
			name: "number keys as the runtime names them", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.createHash({ 0x10: 1, 1.0: 2, 1.5: 3 });\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("16", literalValue("1")), property("1", literalValue("2")), property("1.5", literalValue("3"))},
		},
		{
			name: "as const", language: typescriptLanguage(t), file: "a.ts",
			source: tsImports + "crypto.createHash({ a: 1 } as const);\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("a", literalValue("1"))},
		},
		{
			name: "await", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "async function g() {\n  crypto.createHash(await { a: 1 });\n}\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("a", literalValue("1"))},
		},
		{
			name: "array value", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "jwt.verify('t', 'k', { algorithms: ['HS256'] });\n",
			callee: "verify", index: 2,
			want: []CallArgument{property("algorithms")},
		},
		{
			name: "keys of each kind", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "const k = 'x';\ncrypto.createHash({ [k]: 4, 'it\\'s': 5, 'single': 1, \"double\": 2, 3: 'three', run() {} });\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("single", literalValue("1")), property("double", literalValue("2")), property("3", literalValue("'three'"))},
		},
		{
			name: "two writes", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "let o = { a: 1, c: { d: 1 } };\no = { b: 2, a: 1, c: { d: 2 } };\ncrypto.createHash(o);\n",
			callee: "createHash", index: 0,
			want: []CallArgument{
				property("a", literalValue("1")),
				{Name: "c", Values: []ArgumentValue{}, Properties: []CallArgument{property("d", literalValue("1"), literalValue("2"))}},
				property("b", literalValue("2")),
			},
		},
		{
			name: "variable of a function", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "function g() {\n  const o = { a: 1 };\n  crypto.createHash(o);\n}\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("a", literalValue("1"))},
		},
		{
			name: "parentheses", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.createHash(({ a: 1 }));\n",
			callee: "createHash", index: 0,
			want: []CallArgument{property("a", literalValue("1"))},
		},
		{
			name: "function that returns an object", language: javascriptLanguage(t), file: "a.js",
			source: jsImports + "crypto.createHash(() => ({ a: 1 }));\n",
			callee: "createHash", index: 0,
		},
		{
			name: "typescript as", language: typescriptLanguage(t), file: "a.ts",
			source: tsImports + "const bits: number = 2048;\ncrypto.generateKeyPairSync('rsa', { modulusLength: bits } as any);\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("2048"))},
		},
		{
			name: "typescript satisfies in a variable", language: typescriptLanguage(t), file: "a.ts",
			source: tsImports + "const opts = { modulusLength: 2048 } satisfies Options;\ncrypto.generateKeyPairSync('rsa', opts);\n",
			callee: "generateKeyPairSync", index: 1,
			want: []CallArgument{property("modulusLength", literalValue("2048"))},
		},
		{
			name: "python dictionary", language: pythonLanguage(t), file: "a.py",
			source: pyImports + "jwt.encode({k: 2, \"alg\": \"HS256\", 1: 'one'})\n",
			callee: "jwt//encode", index: 0,
			want: []CallArgument{property("alg", literalValue(`"HS256"`)), property("1", literalValue("'one'"))},
		},
		{
			name: "python dictionary with an unknown spread after its keys", language: pythonLanguage(t), file: "a.py",
			source: pyImports + "jwt.encode({\"alg\": \"HS256\", **extra, \"typ\": \"JWT\"})\n",
			callee: "jwt//encode", index: 0,
			want: []CallArgument{property("typ", literalValue(`"JWT"`))},
		},
		{
			name: "python keyword with a dictionary in a variable", language: pythonLanguage(t), file: "a.py",
			source: pyImports + "headers = {'alg': 'none'}\njwt.encode(p, k, headers=headers)\n",
			callee: "jwt//encode", index: 2,
			want: []CallArgument{property("alg", literalValue("'none'"))},
		},
		{
			name: "python spread of a dictionary in a variable", language: pythonLanguage(t), file: "a.py",
			source: pyImports + "base = {'typ': 'JWT'}\njwt.encode({'alg': 'HS256', **base})\n",
			callee: "jwt//encode", index: 0,
			want: []CallArgument{property("alg", literalValue("'HS256'")), property("typ", literalValue("'JWT'"))},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			args := argumentsOf(t, cg, tc.callee)
			require.Greater(t, len(args), tc.index)
			assert.Equal(t, tc.want, args[tc.index].Properties)
		})
	}
}

func TestObjectArgumentKeepsItsEdges(t *testing.T) {
	cases := []struct {
		name    string
		source  string
		caller  string
		callees []string
	}{
		{name: "call in a property value", source: "f({ a: g(), b: { c: h() } });\n", caller: "a.js", callees: []string{"a.js//g", "a.js//h", "a.js//f"}},
		{name: "method of an object", source: "const api = { run() { helper(); } };\napi.run();\n", caller: "a.js//api//run", callees: []string{"a.js//api//run//helper"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, javascriptLanguage(t), "a.js", tc.source)
			assert.Equal(t, tc.callees, calleesOf(cg, tc.caller))
			assert.Empty(t, cg.Truncations())
		})
	}
}

func TestObjectPropertiesStopAtTheModellingLimits(t *testing.T) {
	var wide strings.Builder
	wide.WriteString("f({ ")
	for i := range maxObjectProperties + 1 {
		fmt.Fprintf(&wide, "p%d: %d, ", i, i)
	}
	wide.WriteString("});\n")

	cg := buildAndClose(t, javascriptLanguage(t), "a.js", wide.String())
	properties := argumentsOf(t, cg, "f")[0].Properties
	require.Len(t, properties, maxObjectProperties)
	assert.Equal(t, "p0", properties[0].Name)
	assert.Equal(t, fmt.Sprintf("p%d", maxObjectProperties-1), properties[maxObjectProperties-1].Name)
	assert.Empty(t, cg.Truncations(), "a modelling limit records no truncation")

	cg = buildAndClose(t, javascriptLanguage(t), "a.js", "f({ a: { b: { c: { d: 1 } } } });\n")
	properties = argumentsOf(t, cg, "f")[0].Properties
	require.Len(t, properties, 1)
	require.Len(t, properties[0].Properties, 1)
	require.Len(t, properties[0].Properties[0].Properties, 1)
	assert.Equal(t, "c", properties[0].Properties[0].Properties[0].Name)
	assert.Nil(t, properties[0].Properties[0].Properties[0].Properties, "the fourth level is dropped")
	assert.Empty(t, cg.Truncations(), "a modelling limit records no truncation")
}

func TestObjectsOfAFileStopAtTheirLimit(t *testing.T) {
	var source strings.Builder
	for i := range maxOverlayObjects + 1 {
		fmt.Fprintf(&source, "const o%d = { a: %d };\n", i, i)
	}
	fmt.Fprintf(&source, "f(o0);\ng(o%d);\n", maxOverlayObjects)

	cg := buildAndClose(t, javascriptLanguage(t), "a.js", source.String())

	require.Equal(t, []TruncationKind{TruncationLocalValues}, truncationKinds(cg))
	assert.Equal(t, fmt.Sprintf("a.js//o%d", maxOverlayObjects), cg.Truncations()[0].Namespace)
	assert.Positive(t, cg.Truncations()[0].Line)
	assert.Nil(t, argumentsOf(t, cg, "f")[0].Properties, "past the limit the overlay gives no object")
	assert.Nil(t, argumentsOf(t, cg, "g")[0].Properties)
}

func TestProperty(t *testing.T) {
	alg := property("alg", literalValue("'none'"))
	argument := CallArgument{Properties: []CallArgument{property("alg", literalValue("'HS256'")), alg}}

	got, found := argument.Property("alg")
	assert.True(t, found)
	assert.Equal(t, alg, got, "the last property of the name wins, as in JavaScript and Python")
	_, found = argument.Property("typ")
	assert.False(t, found)
}

func TestPropertiesJSON(t *testing.T) {
	arguments := []CallArgument{
		{Values: []ArgumentValue{literalValue("'rsa'")}},
		{Values: []ArgumentValue{}, Properties: []CallArgument{property("modulusLength", literalValue("2048"))}},
	}
	data, err := json.Marshal(arguments)
	require.NoError(t, err)

	var fields []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.Len(t, fields, 2)
	assert.NotContains(t, fields[0], "Properties")
	assert.Contains(t, fields[1], "Properties")

	var decoded []CallArgument
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, arguments, decoded)
}

func TestParameterHidesAnOuterObject(t *testing.T) {
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
	}{
		{name: "javascript function", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nfunction g(o) {\n  f(o);\n}\n"},
		{name: "javascript arrow with one parameter", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nconst g = o => f(o);\n"},
		{name: "javascript default value", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nfunction g(o = {}) {\n  f(o);\n}\n"},
		{name: "typescript typed parameter", language: typescriptLanguage(t), file: "a.ts", source: "const o = { a: 1 };\nfunction g(o: Options) {\n  f(o);\n}\n"},
		{name: "python parameter", language: pythonLanguage(t), file: "a.py", source: "o = {'a': 1}\ndef g(o):\n    f(o)\n"},
		{name: "python typed parameter with a default", language: pythonLanguage(t), file: "a.py", source: "o = {'a': 1}\ndef g(o: dict = None):\n    f(o)\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			assert.Nil(t, argumentsOf(t, cg, "f")[0].Properties)
		})
	}

	cg := buildAndClose(t, javascriptLanguage(t), "a.js", "const o = { a: 1 };\nfunction g(p) {\n  f(o);\n}\n")
	assert.Equal(t, []CallArgument{property("a", literalValue("1"))}, argumentsOf(t, cg, "f")[0].Properties, "another parameter hides nothing")
}

func TestObjectWithTooManyValuesGivesNoProperty(t *testing.T) {
	var source strings.Builder
	source.WriteString("let o = { a: 0, b: 1 };\n")
	for i := range maxLocalValues + 4 {
		fmt.Fprintf(&source, "o = { a: %d };\n", i+1)
	}
	source.WriteString("f(o);\n")

	cg := buildAndClose(t, javascriptLanguage(t), "a.js", source.String())

	assert.Nil(t, argumentsOf(t, cg, "f")[0].Properties)
	assert.Empty(t, cg.Truncations(), "the limit of the model records nothing")
}

func TestObjectOfAnotherScopeGivesNoProperty(t *testing.T) {
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
	}{
		{name: "sibling callback", language: javascriptLanguage(t), file: "a.js", source: "it('a', () => { const config = { secret: 'x' }; });\nit('b', () => { const config = make(); f(config); });\n"},
		{name: "function expression parameter", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nx.on('e', function (o) { f(o); });\n"},
		{name: "generator parameter", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nfunction* g(o) { f(o); }\n"},
		{name: "destructured parameter", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nfunction g({ o }) { f(o); }\n"},
		{name: "array parameter", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nfunction g([o]) { f(o); }\n"},
		{name: "loop variable", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nfunction g(xs) { for (const o of xs) { f(o); } }\n"},
		{name: "catch variable", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nfunction g() { try {} catch (o) { f(o); } }\n"},
		{name: "local with no object", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nfunction g() { const o = make(); f(o); }\n"},
		{name: "typescript typed parameter", language: typescriptLanguage(t), file: "a.ts", source: "const o = { a: 1 };\nfunction g(o: Options) { f(o); }\n"},
		{name: "python local with no dictionary", language: pythonLanguage(t), file: "a.py", source: "headers = {'alg': 'none'}\ndef g():\n    headers = build()\n    f(headers)\n"},
		{name: "python loop variable", language: pythonLanguage(t), file: "a.py", source: "headers = {'alg': 'none'}\ndef g(xs):\n    for headers in xs:\n        f(headers)\n"},
		{name: "python lambda parameter", language: pythonLanguage(t), file: "a.py", source: "headers = {'alg': 'none'}\ng = lambda headers: f(headers)\n"},
		{name: "python with name", language: pythonLanguage(t), file: "a.py", source: "headers = {'alg': 'none'}\ndef g():\n    with open() as headers:\n        f(headers)\n"},
		{name: "python with names of a tuple", language: pythonLanguage(t), file: "a.py", source: "headers = {'alg': 'none'}\ndef g():\n    with open() as (headers, x):\n        f(headers)\n"},
		{name: "python with names of a list", language: pythonLanguage(t), file: "a.py", source: "headers = {'alg': 'none'}\ndef g():\n    with open() as [headers, x]:\n        f(headers)\n"},
		{name: "python class attribute in a method", language: pythonLanguage(t), file: "a.py", source: "class C:\n    headers = {'alg': 'none'}\n    def m(self):\n        f(headers)\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			assert.Nil(t, argumentsOf(t, cg, "f")[0].Properties)
		})
	}
}

func TestObjectOfAnOuterScopeKeepsItsProperties(t *testing.T) {
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
	}{
		{name: "after a callback with a parameter of the name", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nxs.forEach(o => g(o));\nf(o);\n"},
		{name: "in a callback", language: javascriptLanguage(t), file: "a.js", source: "const o = { a: 1 };\nit('a', () => { f(o); });\n"},
		{name: "python module dictionary in a function", language: pythonLanguage(t), file: "a.py", source: "o = {'a': 1}\ndef g():\n    f(o)\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			want := []CallArgument{property("a", literalValue("1"))}
			assert.Equal(t, want, argumentsOf(t, cg, "f")[0].Properties)
		})
	}
}

func countProperties(properties []CallArgument) int {
	count := len(properties)
	for _, property := range properties {
		count += countProperties(property.Properties)
	}
	return count
}

func nestedObjects(width int) string {
	var source strings.Builder
	for level, name := range []string{"a", "b", "c"} {
		fmt.Fprintf(&source, "const %s = {", name)
		for i := range width {
			if level == 0 {
				fmt.Fprintf(&source, " p%d: 1,", i)
			} else {
				fmt.Fprintf(&source, " q%d: %s,", i, []string{"a", "b"}[level-1])
			}
		}
		source.WriteString(" };\n")
	}
	return source.String()
}

func TestObjectKeepsAPropertyBudgetOverAllLevels(t *testing.T) {
	cg := buildAndClose(t, javascriptLanguage(t), "a.js", nestedObjects(64)+"f({ z: c });\n")

	properties := argumentsOf(t, cg, "f")[0].Properties
	require.Len(t, properties, 1)
	assert.Equal(t, "z", properties[0].Name)
	assert.LessOrEqual(t, countProperties(properties), maxObjectProperties)
	assert.Empty(t, cg.Truncations(), "a modelling limit records no truncation")
}

func TestPropertiesOfAFileStopAtTheirBudget(t *testing.T) {
	var source strings.Builder
	source.WriteString("const c = {")
	for i := range maxObjectProperties {
		fmt.Fprintf(&source, " p%d: 1,", i)
	}
	source.WriteString(" };\n")
	for range maxAttachedProperties/maxObjectProperties + 1 {
		source.WriteString("f(c);\n")
	}
	source.WriteString("g(c);\n")

	cg := buildAndClose(t, javascriptLanguage(t), "a.js", source.String())

	require.Equal(t, []TruncationKind{TruncationLocalValues}, truncationKinds(cg))
	assert.Positive(t, cg.Truncations()[0].Line)
	assert.Nil(t, argumentsOf(t, cg, "g")[0].Properties, "past the budget an argument gets no property")
}

func TestPropertyWithTooManyValuesGivesNone(t *testing.T) {
	var source strings.Builder
	source.WriteString("import jwt\nx = 0\n")
	for i := range maxArgumentValues + 4 {
		fmt.Fprintf(&source, "x = %d\n", i+1)
	}
	source.WriteString("jwt.encode({'a': x, 'b': 1})\n")

	cg := buildAndClose(t, pythonLanguage(t), "a.py", source.String())

	assert.Equal(t, []CallArgument{property("a"), property("b", literalValue("1"))}, argumentsOf(t, cg, "jwt//encode")[0].Properties)
}

// referencesOf returns the references of the kind from all callers.
func referencesOf(cg *CallGraph, kind CallKind) []CallReference {
	var found []CallReference
	for _, namespace := range slices.Sorted(maps.Keys(cg.Nodes)) {
		for _, ref := range cg.Nodes[namespace].CallsTo {
			if ref.Kind == kind {
				found = append(found, ref)
			}
		}
	}
	return found
}

func TestGoStructLiteralOfAnImportedTypeIsALiteralEdge(t *testing.T) {
	const imports = "\t. \"crypto/rsa\"\n\t\"crypto/tls\"\n\tt2 \"crypto/tls\"\n\t\"crypto/x509\"\n\t\"crypto/x509/pkix\"\n\t\"net/http\"\n\n\t\"example.com/gen\"\n"
	type edge struct {
		callee    string
		arguments []CallArgument
	}
	value := func(namespace string) []ArgumentValue { return []ArgumentValue{{Namespace: namespace}} }
	literals := func(values ...string) []ArgumentValue {
		out := make([]ArgumentValue, len(values))
		for i, v := range values {
			out[i] = literalValue(v)
		}
		return out
	}
	none := []ArgumentValue{}
	cases := []struct {
		name string
		body string
		want []edge
	}{
		{
			name: "keyed fields",
			body: "func f() {\n\t_ = &tls.Config{MinVersion: tls.VersionTLS10, InsecureSkipVerify: true}\n}\n",
			want: []edge{{"crypto//tls//Config", []CallArgument{
				{Name: "MinVersion", Values: value("crypto//tls//VersionTLS10")},
				{Name: "InsecureSkipVerify", Values: []ArgumentValue{literalValue("true")}},
			}}},
		},
		{
			name: "nested literal and positional fields",
			body: "func f() {\n\t_ = x509.Certificate{pkix.Name{CommonName: \"x\"}, 1}\n}\n",
			want: []edge{
				{"crypto//x509//pkix//Name", []CallArgument{{Name: "CommonName", Values: []ArgumentValue{literalValue(`"x"`)}}}},
				{"crypto//x509//Certificate", []CallArgument{{Values: value("crypto//x509//pkix//Name")}, {Values: []ArgumentValue{literalValue("1")}}}},
			},
		},
		{
			name: "generic type",
			body: "func f() {\n\t_ = gen.Box[int]{V: 1}\n}\n",
			want: []edge{{"example.com//gen//Box", []CallArgument{{Name: "V", Values: []ArgumentValue{literalValue("1")}}}}},
		},
		{
			name: "local type, slice and map",
			body: "type local struct{ A int }\n\nfunc f(c tls.Certificate) {\n\t_ = local{A: 1}\n\t_ = []tls.Certificate{c}\n\t_ = map[string]tls.Config{}\n}\n",
		},
		{
			name: "empty literal has an empty list of arguments",
			body: "func f() {\n\t_ = tls.Config{}\n}\n",
			want: []edge{{"crypto//tls//Config", []CallArgument{}}},
		},
		{
			name: "literal in a call argument",
			body: "func f(a string) {\n\ttls.Listen(\"tcp\", a, &tls.Config{MinVersion: 1})\n}\n",
			want: []edge{{"crypto//tls//Config", []CallArgument{{Name: "MinVersion", Values: literals("1")}}}},
		},
		{
			name: "aliased import",
			body: "func f() {\n\t_ = t2.Config{MinVersion: 1}\n}\n",
			want: []edge{{"crypto//tls//Config", []CallArgument{{Name: "MinVersion", Values: literals("1")}}}},
		},
		{
			name: "package level var",
			body: "var cfg = tls.Config{MinVersion: 1}\n",
			want: []edge{{"crypto//tls//Config", []CallArgument{{Name: "MinVersion", Values: literals("1")}}}},
		},
		{
			name: "second type argument adds no edge",
			body: "func f() {\n\t_ = gen.Pair[int, tls.Config]{}\n}\n",
			want: []edge{{"example.com//gen//Pair", []CallArgument{}}},
		},
		{
			name: "comment in a keyed element",
			body: "func f() {\n\t_ = tls.Config{InsecureSkipVerify: // why\n\t\ttrue}\n\t_ = gen.Opt{A: /* c */ 1, B: 2}\n}\n",
			want: []edge{
				{"crypto//tls//Config", []CallArgument{{Name: "InsecureSkipVerify", Values: literals("true")}}},
				{"example.com//gen//Opt", []CallArgument{{Name: "A", Values: literals("1")}, {Name: "B", Values: literals("2")}}},
			},
		},
		{
			name: "elided element of a slice, an array and a map",
			body: "func f() {\n\t_ = []*tls.Config{{MinVersion: 1}}\n\t_ = [...]tls.Config{{MinVersion: 2}}\n\t_ = map[string]tls.Config{\"a\": {MinVersion: 3}}\n\t_ = map[gen.K]int{{A: 4}: 5}\n\t_ = [][]gen.Box[int]{{{V: 6}}}\n}\n",
			want: []edge{
				{"crypto//tls//Config", []CallArgument{{Name: "MinVersion", Values: literals("1")}}},
				{"crypto//tls//Config", []CallArgument{{Name: "MinVersion", Values: literals("2")}}},
				{"crypto//tls//Config", []CallArgument{{Name: "MinVersion", Values: literals("3")}}},
				{"example.com//gen//K", []CallArgument{{Name: "A", Values: literals("4")}}},
				{"example.com//gen//Box", []CallArgument{{Name: "V", Values: literals("6")}}},
			},
		},
		{
			name: "elided element in a field",
			body: "func f() {\n\t_ = &tls.Config{Certificates: []tls.Certificate{{Leaf: nil}}}\n}\n",
			want: []edge{
				{"crypto//tls//Certificate", []CallArgument{{Name: "Leaf", Values: none}}},
				{"crypto//tls//Config", []CallArgument{{Name: "Certificates", Values: none}}},
			},
		},
		{
			name: "literal of an imported map type",
			body: "func f() {\n\t_ = http.Header{\"A\": {\"b\"}, key: \"c\"}\n\t_ = gen.M{\"k\": 1}\n}\n",
			want: []edge{
				{"net//http//Header", []CallArgument{{Values: none}, {Name: "key", Values: literals(`"c"`)}}},
				{"example.com//gen//M", []CallArgument{{Values: literals("1")}}},
			},
		},
		{
			name: "operator that changes the value",
			body: "func f(secure bool) {\n\t_ = tls.Config{InsecureSkipVerify: !secure, SessionTicketsDisabled: !false, MinVersion: -1, MaxVersion: ^0, Rand: +1}\n}\n",
			want: []edge{{"crypto//tls//Config", []CallArgument{
				{Name: "InsecureSkipVerify", Values: none},
				{Name: "SessionTicketsDisabled", Values: none},
				{Name: "MinVersion", Values: literals("-1")},
				{Name: "MaxVersion", Values: none},
				{Name: "Rand", Values: literals("1")},
			}}},
		},
		{
			name: "dot import and local alias add no edge",
			body: "type Alias = tls.Config\n\nfunc f() {\n\t_ = PSSOptions{SaltLength: 1}\n\t_ = Alias{MinVersion: 1}\n}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, goLanguage(t), "a.go", goFile(imports, tc.body))
			var got []edge
			for _, ref := range referencesOf(cg, CallLiteral) {
				got = append(got, edge{ref.CalleeNamespace, ref.Arguments})
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestGoStructLiteralEdgeKeepsTheOtherEdges(t *testing.T) {
	source := goFile("\t\"crypto/tls\"\n\t\"net\"\n", "func f(a string) {\n\tcfg := &tls.Config{MinVersion: version()}\n\ttls.Listen(\"tcp\", a, cfg)\n\tnet.Listen(\"tcp\", a)\n}\n\nfunc version() uint16 { return 0 }\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", source)

	assert.Equal(t, []string{"a.go//f//version", "crypto//tls//Config", "crypto//tls//Listen", "net//Listen"}, calleesOf(cg, "a.go//f"))
	literal := referencesOf(cg, CallLiteral)
	require.Len(t, literal, 1)
	assert.Equal(t, "tls", literal[0].Receiver)
	assert.Equal(t, "Config", literal[0].Method)
	assert.Equal(t, "tls.Config", literal[0].Text, "the site is the type")
	args := argumentsOf(t, cg, "crypto//tls//Listen")
	require.Len(t, args, 3)
	assert.Equal(t, []ArgumentValue{{Namespace: "crypto//tls//Config"}}, args[2].Values, "the value of the literal is its type")
}

func TestSignatureMatchesAGoStructLiteral(t *testing.T) {
	source := goFile("\t\"crypto/tls\"\n", "func f() {\n\t_ = &tls.Config{MinVersion: tls.VersionTLS10}\n}\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", source)

	matcher, err := NewSignatureMatcher([]*callgraphv1.Signature{callSignature("tls.config", core.LanguageCodeGo, MatchAny, "crypto/tls/Config")})
	require.NoError(t, err)
	results, err := matcher.MatchSignatures(cg)
	require.NoError(t, err)
	require.Len(t, results, 1)
	evidences := results[0].MatchedConditions[0].Evidences
	require.Len(t, evidences, 1)
	assert.Equal(t, CallLiteral, evidences[0].Kind)
	field, found := FindArgument(evidences[0].Arguments, -1, "MinVersion")
	require.True(t, found)
	assert.Equal(t, []ArgumentValue{{Namespace: "crypto//tls//VersionTLS10"}}, field.Values)
}

func TestUnaryOperatorInAnArgument(t *testing.T) {
	literals := func(values ...string) []ArgumentValue {
		out := make([]ArgumentValue, len(values))
		for i, v := range values {
			out[i] = literalValue(v)
		}
		return out
	}
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
		callee   string
		want     [][]ArgumentValue
	}{
		{
			name:     "go",
			language: goLanguage(t),
			file:     "a.go",
			source:   goFile("\t\"fmt\"\n", "func f(ok bool, m int, ch chan int, x int) {\n\tfmt.Println(-1, !ok, ^m, <-ch, +2, -x, -1.5)\n}\n"),
			callee:   "fmt//Println",
			want:     [][]ArgumentValue{literals("-1"), {}, {}, {}, literals("2"), {}, literals("-1.5")},
		},
		{
			name:     "go local name",
			language: goLanguage(t),
			file:     "a.go",
			source:   goFile("\t\"fmt\"\n", "func f() {\n\tb := -2048\n\tfmt.Println(b)\n}\n"),
			callee:   "fmt//Println",
			want:     [][]ArgumentValue{literals("-2048")},
		},
		{
			name:     "java",
			language: javaLanguage(t),
			file:     "C.java",
			source:   "class C { void m(boolean x, int y) { k.f(-1, !x, ~y, +2, -y, -1.5, -'a'); } }\n",
			callee:   "k//f",
			want:     [][]ArgumentValue{literals("-1"), {}, {}, literals("2"), {}, literals("-1.5"), {}},
		},
		{
			name:     "python",
			language: pythonLanguage(t),
			file:     "a.py",
			source:   "def m(x, y):\n    f(-1, not x, ~y, +2, -y, -1.5)\n",
			callee:   "f",
			want:     [][]ArgumentValue{literals("-1"), {}, {}, literals("2"), {}, literals("-1.5")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			var got [][]ArgumentValue
			for _, argument := range argumentsOf(t, cg, tc.callee) {
				got = append(got, argument.Values)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestGoStructLiteralKeepsAtMostTheFieldBudget(t *testing.T) {
	var body strings.Builder
	body.WriteString("func f() {\n\t_ = gen.List{")
	for i := range maxObjectProperties + 10 {
		_, err := fmt.Fprintf(&body, "%d, ", i)
		require.NoError(t, err)
	}
	body.WriteString("}\n}\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", goFile("\t\"example.com/gen\"\n", body.String()))

	literal := referencesOf(cg, CallLiteral)
	require.Len(t, literal, 1)
	require.Len(t, literal[0].Arguments, maxObjectProperties)
	assert.Equal(t, []ArgumentValue{literalValue(fmt.Sprint(maxObjectProperties - 1))}, literal[0].Arguments[maxObjectProperties-1].Values)
	assert.Empty(t, cg.Truncations(), "the budget is a limit of the model")
}

func TestGoElidedLiteralHasItsOwnSite(t *testing.T) {
	source := goFile("\t\"crypto/tls\"\n", "func f() {\n\t_ = []*tls.Config{{MinVersion: 1}, {MinVersion: 2}}\n}\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", source)

	literal := referencesOf(cg, CallLiteral)
	require.Len(t, literal, 2)
	for i, text := range []string{"{MinVersion: 1}", "{MinVersion: 2}"} {
		assert.Equal(t, text, literal[i].Text)
		assert.Equal(t, "tls", literal[i].Receiver)
		assert.Equal(t, "Config", literal[i].Method)
	}
	assert.NotEqual(t, literal[0].Site, literal[1].Site)
}

func TestSignatureEvidenceTellsALiteralFromACall(t *testing.T) {
	source := goFile("\t\"crypto/tls\"\n", "func f(a string) {\n\ttls.Dial(\"tcp\", a, &tls.Config{})\n}\n")
	cg := buildAndClose(t, goLanguage(t), "a.go", source)

	matcher, err := NewSignatureMatcher([]*callgraphv1.Signature{callSignature("tls", core.LanguageCodeGo, MatchAny, "crypto/tls/*")})
	require.NoError(t, err)
	results, err := matcher.MatchSignatures(cg)
	require.NoError(t, err)
	require.Len(t, results, 1)
	kinds := map[string]CallKind{}
	for _, evidence := range results[0].MatchedConditions[0].Evidences {
		kinds[evidence.Callee.Namespace] = evidence.Kind
	}
	assert.Equal(t, map[string]CallKind{"crypto//tls//Config": CallLiteral, "crypto//tls//Dial": CallCall}, kinds)
}

func TestJavaChainGivesTheFirstCallItsOwnArguments(t *testing.T) {
	const imports = "import java.security.KeyFactory;\nimport java.security.MessageDigest;\nimport javax.crypto.Cipher;\n"
	cases := []struct {
		name   string
		body   string
		callee string
		want   []CallArgument
	}{
		{name: "two calls", body: "KeyFactory.getInstance(\"RSA\").generatePublic(spec);", callee: "KeyFactory//getInstance", want: []CallArgument{{Values: []ArgumentValue{literalValue(`"RSA"`)}}}},
		{name: "digest", body: "MessageDigest.getInstance(\"SHA-256\").digest(b);", callee: "MessageDigest//getInstance", want: []CallArgument{{Values: []ArgumentValue{literalValue(`"SHA-256"`)}}}},
		{name: "three calls", body: "Cipher.getInstance(\"AES\").getParameters().getEncoded(\"x\", 1);", callee: "Cipher//getInstance", want: []CallArgument{{Values: []ArgumentValue{literalValue(`"AES"`)}}}},
		{name: "call on a creation", body: "new B(\"k\").build(1);", callee: "B//build", want: []CallArgument{{Values: []ArgumentValue{literalValue("1")}}}},
		{name: "chain on a creation", body: "new B(\"k\").with(2).build(1);", callee: "B//with", want: []CallArgument{{Values: []ArgumentValue{literalValue("2")}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, javaLanguage(t), "C.java", imports+"class C { void f(Object spec, byte[] b) { "+tc.body+" } }\n")
			assert.Equal(t, tc.want, argumentsOf(t, cg, tc.callee))
		})
	}
}

func TestJavaQualifiedConstantInAnArgumentGivesOneValue(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []ArgumentValue
	}{
		{name: "constant of a class of the package", body: "SSLContext.getInstance(Constants.TLS);", want: []ArgumentValue{{Namespace: "Constants//TLS"}}},
		{name: "constant of an imported class", body: "SSLContext.getInstance(StandardNames.TLS_V13);", want: []ArgumentValue{{Namespace: "org//example//StandardNames//TLS_V13"}}},
		{name: "two fields", body: "SSLContext.getInstance(Names.Tls.V13);", want: []ArgumentValue{{Namespace: "Names//Tls//V13"}}},
		{name: "constant in parentheses", body: "SSLContext.getInstance((Constants.TLS));", want: []ArgumentValue{{Namespace: "Constants//TLS"}}},
		{name: "constants in a ternary", body: "SSLContext.getInstance(x ? StandardNames.TLS_V13 : Constants.TLS);", want: []ArgumentValue{{Namespace: "org//example//StandardNames//TLS_V13"}, {Namespace: "Constants//TLS"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := "import javax.net.ssl.SSLContext;\nimport org.example.StandardNames;\nclass C { void f() { " + tc.body + " } }\n"
			cg := buildAndClose(t, javaLanguage(t), "C.java", source)
			args := argumentsOf(t, cg, "getInstance")
			require.Len(t, args, 1)
			assert.Equal(t, tc.want, args[0].Values)
		})
	}
}

func TestJavaQualifiedConstantOutsideAnArgumentKeepsItsValue(t *testing.T) {
	source := "import org.example.A;\nclass C { void f() { Object x = A.B; x.m(); } }\n"
	cg := buildAndClose(t, javaLanguage(t), "C.java", source)

	assert.Equal(t, []string{"org//example//A//m", "C.java//C//f//B//m"}, calleesOf(cg, "C.java//C//f"), "the receiver keeps the names of today")
}

func TestJavaQualifiedConstantOfANameWithManyValuesRecordsNothing(t *testing.T) {
	var source strings.Builder
	source.WriteString("import javax.net.ssl.SSLContext;\nclass C { void f() { Object n = null;\n")
	for i := range maxPolymorphicResolutions + 1 {
		fmt.Fprintf(&source, "n = \"v%d\";\n", i)
	}
	source.WriteString("SSLContext.getInstance(n.TLS); } }\n")

	cg := buildAndClose(t, javaLanguage(t), "C.java", source.String())

	assert.Empty(t, cg.Truncations())
	assert.Empty(t, argumentsOf(t, cg, "getInstance")[0].Values)
}

func TestObjectOfAnOuterLetThatACallbackWrites(t *testing.T) {
	cases := []struct {
		name   string
		source string
	}{
		{name: "test callbacks", source: "describe('x', () => {\n  let cfg;\n  beforeEach(() => { cfg = { a: 1 }; });\n  it('y', () => { f(cfg); });\n});\n"},
		{name: "functions of a module", source: "let client;\nfunction init() { client = { a: 1 }; }\nfunction use() { f(client); }\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, javascriptLanguage(t), "a.js", tc.source)
			assert.Equal(t, []CallArgument{property("a", literalValue("1"))}, argumentsOf(t, cg, "f")[0].Properties)
		})
	}
}

func TestObjectOfASecondDeclarationInOneFunctionGivesNoProperty(t *testing.T) {
	source := "function g(a) {\n  if (a) { const c = { alg: 'none' }; } else { let c; c = load(); f(c); }\n}\n"
	cg := buildAndClose(t, javascriptLanguage(t), "a.js", source)

	assert.Nil(t, argumentsOf(t, cg, "f")[0].Properties)
}

func TestScopesStopAtTheirDepth(t *testing.T) {
	source := "const o = { a: 1 };\nx = " + strings.Repeat("(o) => ", maxScopeDepth+10) + "f(o);\n"
	cg := buildAndClose(t, javascriptLanguage(t), "a.js", source)

	assert.Nil(t, argumentsOf(t, cg, "f")[0].Properties, "past the depth a name gives no object")
	assert.Empty(t, cg.Truncations())
}

// callOf returns the one call whose Method is method.
func callOf(t *testing.T, cg *CallGraph, method string) CallReference {
	t.Helper()
	var found []CallReference
	for _, namespace := range slices.Sorted(maps.Keys(cg.Nodes)) {
		for _, ref := range cg.Nodes[namespace].CallsTo {
			if ref.Method == method {
				found = append(found, ref)
			}
		}
	}
	require.Len(t, found, 1, "calls of %s", method)
	return found[0]
}

func TestJavaReceiverHasItsDeclaredType(t *testing.T) {
	const imports = "import java.security.KeyPairGenerator;\nimport java.util.List;\nimport javax.crypto.Mac;\n"
	const kpg = "java//security//KeyPairGenerator"
	cases := []struct {
		name   string
		class  string
		callee string
		want   []string
	}{
		{
			name:   "local",
			class:  "void m() { KeyPairGenerator g = KeyPairGenerator.getInstance(\"RSA\"); g.initialize(2048); }",
			callee: "g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "field declared after the method",
			class:  "void m() { g.initialize(2048); }\nprivate KeyPairGenerator g;",
			callee: "g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "field of this",
			class:  "private KeyPairGenerator g;\nvoid m(Mac g) { this.g.initialize(2048); }",
			callee: "C.java//C//this//g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "parameter",
			class:  "void m(KeyPairGenerator g) { g.initialize(2048); }",
			callee: "g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "constructor parameter",
			class:  "C(final KeyPairGenerator g) { g.initialize(2048); }",
			callee: "g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "type with type arguments",
			class:  "void m() { List<String> g = make(); g.initialize(2048); }",
			callee: "g//initialize",
			want:   []string{"java//util//List"},
		},
		{
			name:   "full name",
			class:  "void m(java.security.Signature g) { g.initialize(2048); }",
			callee: "g//initialize",
			want:   []string{"java//security//Signature"},
		},
		{
			name:   "class of the package keeps its name",
			class:  "void m(Helper g) { g.initialize(2048); }",
			callee: "g//initialize",
			want:   []string{"Helper"},
		},
		{
			name:   "local and the field it hides",
			class:  "private Mac g;\nvoid m() { KeyPairGenerator g = make(); g.initialize(2048); }",
			callee: "g//initialize",
			want:   []string{kpg, "javax//crypto//Mac"},
		},
		{
			name:   "local of a block and the field after the block",
			class:  "private Mac g;\nvoid m(boolean x) { if (x) { KeyPairGenerator g = null; } g.initialize(2048); }",
			callee: "g//initialize",
			want:   []string{kpg, "javax//crypto//Mac"},
		},
		{
			name:   "var hides a field",
			class:  "private Mac g;\nvoid m() { var g = KeyPairGenerator.getInstance(\"RSA\"); g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "array local hides a field",
			class:  "private Mac g;\nvoid m() { int[] g = null; g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "array declarator",
			class:  "void m() { KeyPairGenerator g[] = null; g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "array parameter",
			class:  "void m(KeyPairGenerator g[]) { g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "variable arity parameter",
			class:  "void m(KeyPairGenerator... g) { g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "primitive parameter hides a field",
			class:  "private Mac g;\nvoid m(int g) { g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "variable of an enhanced for",
			class:  "private Mac g;\nvoid m(List<KeyPairGenerator> gens) { for (KeyPairGenerator g : gens) { g.initialize(2048); } }",
			callee: "C.java//C//m//g//initialize",
			want:   []string{kpg, "javax//crypto//Mac"},
		},
		{
			name:   "catch parameter",
			class:  "void m() { try { run(); } catch (KeyPairGenerator g) { g.initialize(2048); } }",
			callee: "C.java//C//m//g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "catch parameter of two types",
			class:  "private Mac g;\nvoid m() { try { run(); } catch (KeyPairGenerator | Mac g) { g.initialize(2048); } }",
			callee: "C.java//C//m//g//initialize",
		},
		{
			name:   "resource",
			class:  "void m() { try (KeyPairGenerator g = open()) { g.initialize(2048); } }",
			callee: "C.java//C//m//g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "untyped lambda parameter hides a field",
			class:  "private Mac g;\nvoid m() { run(g -> g.initialize(2048)); }",
			callee: "C.java//C//m//g//initialize",
		},
		{
			name:   "typed lambda parameter",
			class:  "void m() { run((KeyPairGenerator g) -> g.initialize(2048)); }",
			callee: "C.java//C//m//g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "variable of an instanceof pattern",
			class:  "void m(Object o) { if (o instanceof KeyPairGenerator g) { g.initialize(2048); } }",
			callee: "C.java//C//m//g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "variable of a type pattern",
			class:  "void m(Object o) { switch (o) { case KeyPairGenerator g -> g.initialize(2048); default -> {} } }",
			callee: "C.java//C//m//g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "variable of a record pattern",
			class:  "void m(Object o) { switch (o) { case Box(KeyPairGenerator g) -> g.initialize(2048); default -> {} } }",
			callee: "C.java//C//m//g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "reassignment keeps the declared type",
			class:  "void m() { KeyPairGenerator g = a(); g = b(); g.initialize(2048); }",
			callee: "C.java//C//m//g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "field of another object",
			class:  "private KeyPairGenerator g;\nvoid m(C other) { other.g.initialize(2048); }",
			callee: "other//g//initialize",
		},
		{
			name:   "field of a superclass",
			class:  "void m() { g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "parameter of a method of an anonymous class",
			class:  "Object m() { return run(new Fn<KeyPairGenerator>() { public Object apply(KeyPairGenerator g) { g.initialize(2048); return null; } }); }",
			callee: "g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "field of an anonymous class",
			class:  "Object m() { return new Fn() { private KeyPairGenerator g; public Object apply() { g.initialize(2048); return null; } }; }",
			callee: "g//initialize",
			want:   []string{kpg},
		},
		{
			name:   "var gives no type",
			class:  "void m() { var g = KeyPairGenerator.getInstance(\"RSA\"); g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "type parameter of a method gives no type",
			class:  "<T> void m(T g) { g.initialize(2048); }",
			callee: "g//initialize",
		},
		{
			name:   "name of another method gives no type",
			class:  "void a(KeyPairGenerator g) {}\nvoid m(Object o) { g.initialize(2048); }",
			callee: "g//initialize",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, javaLanguage(t), "C.java", imports+"class C {\n"+tc.class+"\n}\n")
			call := callOf(t, cg, "initialize")
			assert.Equal(t, tc.callee, call.CalleeNamespace, "the callee does not change")
			assert.Equal(t, tc.want, call.ReceiverTypes)
		})
	}
}

func TestJavaFirstCallOfAChainHasTheTypeOfItsReceiver(t *testing.T) {
	cg := buildAndClose(t, javaLanguage(t), "C.java", "import java.security.KeyPairGenerator;\nclass C {\nvoid m(KeyPairGenerator g) { g.genKeyPair().getPublic(); }\n}\n")
	call := callOf(t, cg, "getPublic")
	assert.Equal(t, "g//genKeyPair", call.CalleeNamespace)
	assert.Equal(t, []string{"java//security//KeyPairGenerator"}, call.ReceiverTypes)
}

func TestJavaReceiverOfANestedClassOrARecord(t *testing.T) {
	const imports = "import java.security.KeyPairGenerator;\n"
	cases := []struct {
		name   string
		source string
		want   []string
	}{
		{name: "static nested class", source: "class C {\nstatic class N {\nKeyPairGenerator g;\nvoid m() { g.initialize(2048); }\n}\n}\n", want: []string{"java//security//KeyPairGenerator"}},
		{name: "field of the outer class", source: "class C {\nKeyPairGenerator g;\nclass I {\nvoid m() { g.initialize(2048); }\n}\n}\n", want: []string{"java//security//KeyPairGenerator"}},
		{name: "record component", source: "record R(KeyPairGenerator g) {\nvoid m() { g.initialize(2048); }\n}\n", want: []string{"java//security//KeyPairGenerator"}},
		{name: "class of the file before its use", source: "class Helper {}\nclass C {\nvoid m(Helper g) { g.initialize(2048); }\n}\n", want: []string{"Helper"}},
		{name: "class of the file after its use", source: "class C {\nvoid m(Later g) { g.initialize(2048); }\n}\nclass Later {}\n", want: []string{"Later"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, javaLanguage(t), "C.java", imports+tc.source)
			assert.Equal(t, tc.want, callOf(t, cg, "initialize").ReceiverTypes)
		})
	}
}

func TestJavaTypeParameterOfAClassGivesNoType(t *testing.T) {
	cg := buildAndClose(t, javaLanguage(t), "C.java", "class C<T> {\nprivate T g;\nvoid m() { g.initialize(2048); }\n}\n")
	assert.Empty(t, callOf(t, cg, "initialize").ReceiverTypes)
}

func TestJavaDeclaredTypesStopAtTheirLimit(t *testing.T) {
	var source strings.Builder
	source.WriteString("class C {\nvoid m() {\n")
	for i := range maxOverlayNodes + 1 {
		_, err := fmt.Fprintf(&source, "Mac v%d;\n", i)
		require.NoError(t, err)
	}
	source.WriteString("v0.init(1);\n}\n}\n")
	cg := buildAndClose(t, javaLanguage(t), "C.java", source.String())

	assert.Empty(t, callOf(t, cg, "init").ReceiverTypes, "past the limit an outer name could answer, so none does")
	require.Len(t, cg.Truncations(), 1)
	assert.Equal(t, TruncationLocalValues, cg.Truncations()[0].Kind)
}

func TestSignatureMatchesAJavaCallByTheTypeOfItsReceiver(t *testing.T) {
	const imports = "import java.security.KeyPairGenerator;\n"
	signature := &callgraphv1.Signature{
		Id: "rsa.size",
		Languages: map[string]*callgraphv1.Signature_LanguageMatcher{
			string(core.LanguageCodeJava): {Match: MatchAny, Conditions: []*callgraphv1.Signature_LanguageMatcher_SignatureCondition{{
				Type:  "call",
				Value: "java.security.KeyPairGenerator.initialize",
				Args:  []*callgraphv1.Signature_LanguageMatcher_SignatureCondition_Argument{{Index: 0, Values: []string{"2048"}}},
			}}},
		},
	}
	cases := []struct {
		name   string
		class  string
		callee string
	}{
		{name: "local name", class: "void m() { KeyPairGenerator g = KeyPairGenerator.getInstance(\"RSA\"); g.initialize(2048); g.initialize(1024); }", callee: "g//initialize"},
		{name: "callee with the type", class: "void m() { KeyPairGenerator g = new KeyPairGenerator(); g.initialize(2048); }", callee: "java//security//KeyPairGenerator//initialize"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, javaLanguage(t), "C.java", imports+"class C {\n"+tc.class+"\n}\n")
			matcher, err := NewSignatureMatcher([]*callgraphv1.Signature{signature})
			require.NoError(t, err)
			results, err := matcher.MatchSignatures(cg)
			require.NoError(t, err)
			require.Len(t, results, 1)
			evidences := results[0].MatchedConditions[0].Evidences
			require.Len(t, evidences, 1, "one evidence for one call")
			assert.Equal(t, tc.callee, evidences[0].Callee.Namespace)
			assert.Equal(t, []string{"java//security//KeyPairGenerator"}, evidences[0].ReceiverTypes)
			assert.Equal(t, []ArgumentValue{literalValue("2048")}, evidences[0].Arguments[0].Values)
		})
	}
}

func TestSignatureSkipsAReceiverOfAnotherClassOfTheName(t *testing.T) {
	cases := []struct {
		name      string
		source    string
		signature string
	}{
		{name: "class of the package", source: "class C {\nvoid m(KeyPairGenerator g) { g.initialize(2048); }\n}\n", signature: "java.security.KeyPairGenerator.initialize"},
		{name: "class of another import", source: "import org.example.Cipher;\nclass C {\nvoid m(Cipher c) { c.init(1); }\n}\n", signature: "javax.crypto.Cipher.init"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, javaLanguage(t), "C.java", tc.source)
			matcher, err := NewSignatureMatcher([]*callgraphv1.Signature{callSignature("crypto", core.LanguageCodeJava, MatchAny, tc.signature)})
			require.NoError(t, err)
			results, err := matcher.MatchSignatures(cg)
			require.NoError(t, err)
			assert.Empty(t, results)
		})
	}
}

func TestWildcardSignatureGivesACallWithItsTypeOnce(t *testing.T) {
	source := "import java.security.KeyPairGenerator;\nimport java.security.KeyPairGeneratorSpi;\nclass C {\nvoid m() { KeyPairGeneratorSpi g = new KeyPairGenerator(); g.initialize(2048); }\n}\n"
	cg := buildAndClose(t, javaLanguage(t), "C.java", source)
	require.Equal(t, "java//security//KeyPairGenerator//initialize", callOf(t, cg, "initialize").CalleeNamespace)

	matcher, err := NewSignatureMatcher([]*callgraphv1.Signature{callSignature("java.security", core.LanguageCodeJava, MatchAny, "java.security.*")})
	require.NoError(t, err)
	matched, err := matcher.MatchSignatures(cg)
	require.NoError(t, err)
	require.Len(t, matched, 1)
	var sites []string
	for _, evidence := range matched[0].MatchedConditions[0].Evidences {
		sites = append(sites, evidence.Text)
	}
	assert.Equal(t, []string{"KeyPairGenerator", "g.initialize"}, sites, "the callee and the type of its receiver hold one call")
}

// TestNameThatTheFileHidesOrWritesGivesNoWrongValue holds the adversarial
// inputs of the final review: each gave one confident wrong value.
func TestNameThatTheFileHidesOrWritesGivesNoWrongValue(t *testing.T) {
	const pyImports = "import hashlib, jwt\nfrom cryptography.hazmat.primitives.asymmetric import rsa\n"
	const jsImports = "const crypto = require('crypto');\n"
	const goImports = "\t\"crypto/ecdsa\"\n\t\"crypto/elliptic\"\n\t\"crypto/rand\"\n\t\"crypto/rsa\"\n"
	literals := func(values ...string) []ArgumentValue {
		out := make([]ArgumentValue, len(values))
		for i, v := range values {
			out[i] = literalValue(v)
		}
		return out
	}
	none := []ArgumentValue{}
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
		callee   string
		index    int
		keyword  string
		property string
		want     []ArgumentValue
	}{
		{name: "python parameter hides a module name in a keyword", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 4096\ndef f(bits):\n    rsa.generate_private_key(public_exponent=65537, key_size=bits)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python loop variable", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 4096\ndef f(xs):\n    for bits in xs:\n        rsa.generate_private_key(65537, key_size=bits)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python with target", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 4096\ndef f(p):\n    with open(p) as bits:\n        rsa.generate_private_key(65537, key_size=bits)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python walrus", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 4096\ndef f():\n    if (bits := read()):\n        rsa.generate_private_key(65537, key_size=bits)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python lambda parameter", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 4096\nf = lambda bits: rsa.generate_private_key(65537, key_size=bits)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python compound assignment", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f():\n    n = 1024\n    n *= 2\n    rsa.generate_private_key(65537, key_size=n)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python write of unknown value", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f():\n    m = 2048\n    m = pick()\n    rsa.generate_private_key(65537, key_size=m)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python parameter that the function writes", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 4096\ndef f(bits):\n    bits = 2048\n    rsa.generate_private_key(65537, key_size=bits)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: literals("2048")},
		{name: "python module name with no inner declaration", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 4096\ndef f():\n    rsa.generate_private_key(65537, key_size=bits)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: literals("4096")},
		{name: "js outer name with no inner declaration", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 1024;\nfunction g(x) { crypto.f(bits); }\n", callee: "crypto//f", want: literals("1024")},
		{name: "java field with no inner declaration", language: javaLanguage(t), file: "B.java", source: "class B {\nprivate int keySize = 1024;\nvoid u() { kpg.initialize(keySize); }\n}\n", callee: "initialize", want: literals("1024")},
		{name: "python concatenation", language: pythonLanguage(t), file: "a.py", source: pyImports + "hashlib.new(name=\"sha\" + \"1\")\n", callee: "hashlib//new", index: -1, keyword: "name", want: none},
		{name: "js parameter in a property", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 1024;\nfunction g(bits) { crypto.generateKeyPairSync('rsa', { modulusLength: bits }); }\n", callee: "generateKeyPairSync", index: 1, property: "modulusLength", want: none},
		{name: "js destructured parameter", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 1024;\nfunction m({ bits }) { crypto.f(bits); }\n", callee: "crypto//f", want: none},
		{name: "js parameter in a shorthand property", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const modulusLength = 1024;\nfunction g(modulusLength) { crypto.generateKeyPairSync('rsa', { modulusLength }); }\n", callee: "generateKeyPairSync", index: 1, property: "modulusLength", want: none},
		{name: "js two callbacks of one namespace write the name", language: javascriptLanguage(t), file: "a.js", source: jsImports + "it(function () { const algorithm = 'RS256'; crypto.a({ algorithm }); });\nit(function () { const algorithm = 'ES256'; crypto.x({ algorithm }); });\n", callee: "crypto//x", index: 0, property: "algorithm", want: literals("'RS256'", "'ES256'")},
		{name: "js arrow parameter", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 1024;\nconst h = (bits) => crypto.b(bits);\n", callee: "crypto//b", want: none},
		{name: "js for of", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 1024;\nfunction n(xs) { for (const bits of xs) crypto.h(bits); }\n", callee: "crypto//h", want: none},
		{name: "js catch parameter", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 1024;\nfunction c() { try { run(); } catch (bits) { crypto.i(bits); } }\n", callee: "crypto//i", want: none},
		{name: "js compound assignment", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k() { let n = 1024; n *= 2; crypto.c(n); }\n", callee: "crypto//c", want: none},
		{name: "js increment", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k() { for (let n = 1; n < 3; n++) crypto.g(n); }\n", callee: "crypto//g", want: none},
		{name: "js write of unknown value", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k() { let m = 2048; m = pick(); crypto.d(m); }\n", callee: "crypto//d", want: none},
		{name: "js local of a nested block", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 1024;\nfunction l() { { let bits = 512; use(bits) } crypto.e(bits); }\n", callee: "crypto//e", want: literals("512", "1024")},
		{name: "js object of a nested block", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const opts = { modulusLength: 2048 };\nfunction j() { { let opts = { modulusLength: 512 }; use(opts) } crypto.generateKeyPairSync('rsa', opts); }\n", callee: "generateKeyPairSync", index: 1, property: "modulusLength", want: literals("2048", "512")},
		{name: "js template string", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.createHash(`md${5}`);\n", callee: "createHash", want: none},
		{name: "js concatenation", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.createCipheriv('aes-' + n);\n", callee: "createCipheriv", want: none},
		{name: "java parameter hides a field", language: javaLanguage(t), file: "B.java", source: "class B {\nprivate int keySize = 1024;\nvoid setKeySize(int keySize) { kpg.initialize(keySize); }\n}\n", callee: "initialize", want: none},
		{name: "java loop variable hides a field", language: javaLanguage(t), file: "A.java", source: "class A {\nstatic final String ALG = \"DES\";\nvoid r(java.util.List<String> algs) { for (String ALG : algs) Cipher.getInstance(ALG); }\n}\n", callee: "getInstance", want: none},
		{name: "java lambda parameter hides a field", language: javaLanguage(t), file: "A.java", source: "class A {\nstatic final int BITS = 1024;\nvoid r() { x.forEach(BITS -> g.f(BITS)); }\n}\n", callee: "g//f", want: none},
		{name: "java compound assignment", language: javaLanguage(t), file: "A.java", source: "class A { void r() { int n = 1024; n *= 2; g.f(n); } }\n", callee: "g//f", want: none},
		{name: "java increment", language: javaLanguage(t), file: "A.java", source: "class A { void r() { for (int n = 512; n < 9; n++) { g.f(n); } } }\n", callee: "g//f", want: none},
		{name: "java write of unknown value", language: javaLanguage(t), file: "A.java", source: "class A { void r() { int m = 2048; m = pick(); g.f(m); } }\n", callee: "g//f", want: none},
		{name: "java concatenation", language: javaLanguage(t), file: "A.java", source: "class A { void r() { Cipher.getInstance(\"AES/\" + mode() + \"/NoPadding\"); } }\n", callee: "getInstance", want: none},
		{name: "java local of a nested block and the field", language: javaLanguage(t), file: "A.java", source: "class A {\nint g = 1;\nvoid r(boolean x) { if (x) { int g = 2; } k.f(g); }\n}\n", callee: "k//f", want: literals("2", "1")},
		{name: "go compound assignment", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tn := 1024\n\tn *= 2\n\trsa.GenerateKey(rand.Reader, n)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//n"}}},
		{name: "go for loop", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tfor n := 1024; n <= 4096; n *= 2 {\n\t\trsa.GenerateKey(rand.Reader, n)\n\t}\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//n"}}},
		{name: "go increment", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tn := 2048\n\tn++\n\trsa.GenerateKey(rand.Reader, n)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//n"}}},
		{name: "go write of unknown value", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tn := 2048\n\tn = pick()\n\trsa.GenerateKey(rand.Reader, n)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//n"}}},
		{name: "go curve of unknown value", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tc := elliptic.P256()\n\tc = pickCurve()\n\tecdsa.GenerateKey(c, rand.Reader)\n}\n"), callee: "ecdsa//GenerateKey", index: 0, want: []ArgumentValue{{Namespace: "a.go//f//c"}}},
		{name: "go write of two values from one call", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tn := 2048\n\tn, err = pick()\n\trsa.GenerateKey(rand.Reader, n)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//n"}}},
		{name: "go address of a name", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tn := 2048\n\tfill(&n)\n\trsa.GenerateKey(rand.Reader, n)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//n"}}},
		{name: "go local of a nested block", language: goLanguage(t), file: "a.go", source: goFile(goImports, "const bits = 1024\n\nfunc f(x bool) {\n\tif x {\n\t\tbits := 512\n\t\t_ = bits\n\t}\n\trsa.GenerateKey(rand.Reader, bits)\n}\n"), callee: "GenerateKey", index: 1, want: literals("512", "1024")},
		{name: "js destructured require at the top", language: javascriptLanguage(t), file: "a.js", source: "const { UP } = require(\"./util\");\nfunction u() { check(UP); }\n", callee: "check", want: []ArgumentValue{{Namespace: ".//util//UP", Literal: true}}},
		{name: "js destructured require in a function", language: javascriptLanguage(t), file: "a.js", source: "function u() { const { createHash } = require('crypto'); f2(createHash); }\n", callee: "f2", want: []ArgumentValue{{Namespace: "crypto//createHash", Literal: true}}},
		{name: "js subscript", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.k(sizes[2048]);\n", callee: "crypto//k", want: none},
		{name: "go index", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f(sizes []int) {\n\trsa.GenerateKey(rand.Reader, sizes[1])\n}\n"), callee: "GenerateKey", index: 1, want: none},
		{name: "go local of an index", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f(sizes []int) {\n\tn := sizes[1]\n\trsa.GenerateKey(rand.Reader, n)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//n"}}},
		{name: "java array access", language: javaLanguage(t), file: "A.java", source: "class A {\nstatic final int[] SIZES = {512, 2048};\nvoid r() { k.initialize(SIZES[1]); }\n}\n", callee: "initialize", want: none},
		{name: "java switch expression", language: javaLanguage(t), file: "A.java", source: "class A { void r(int lvl) { int n = switch (lvl) { case 1 -> 1024; default -> 2048; }; k.initialize(n); } }\n", callee: "initialize", want: none},
		{name: "python subscript", language: pythonLanguage(t), file: "a.py", source: pyImports + "rsa.generate_private_key(65537, key_size=sizes[1])\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "js destructuring assignment", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k(list) { let m = 'sha256'; [m] = list; crypto.createHash(m); }\n", callee: "createHash", want: none},
		{name: "js for of with no declaration", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k(list) { let w = 'sha256'; for (w of list) {} crypto.createHash(w); }\n", callee: "createHash", want: none},
		{name: "python tuple write", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f():\n    k = 2048\n    k, j = load()\n    rsa.generate_private_key(65537, key_size=k)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python for tuple", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f(pairs):\n    w = 2048\n    for w, _ in pairs:\n        pass\n    rsa.generate_private_key(65537, key_size=w)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "js write in another function", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096;\nfunction never() { bits = 512; }\nfunction n1() { crypto.a(bits); }\n", callee: "crypto//a", want: literals("4096", "512")},
		{name: "js write of unknown value in another function", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096;\nfunction lower() { bits = pick(); }\nfunction n1() { crypto.a(bits); }\n", callee: "crypto//a", want: none},
		{name: "java field that another method writes", language: javaLanguage(t), file: "A.java", source: "class A {\nprivate int keySize = 2048;\nvoid weaken() { keySize = 512; }\nvoid a1() { k.initialize(keySize); }\n}\n", callee: "initialize", want: literals("2048", "512")},
		{name: "java field that another method writes through this", language: javaLanguage(t), file: "A.java", source: "class A {\nprivate String alg = \"AES\";\nvoid weaken(String a) { this.alg = a; }\nvoid a1() { Cipher.getInstance(alg); }\n}\n", callee: "getInstance", want: []ArgumentValue{literalValue(`"AES"`), {Namespace: "A.java//A//weaken//a"}}},
		{name: "go range with = writes an existing name", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f(sizes []int) {\n\tbits := 4096\n\tfor _, bits = range sizes {\n\t\trsa.GenerateKey(rand.Reader, bits)\n\t}\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//bits"}}},
		{name: "go receive with = writes an existing name", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f(ch chan int) {\n\tb2 := 4096\n\tselect {\n\tcase b2 = <-ch:\n\t}\n\trsa.GenerateKey(rand.Reader, b2)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//b2"}}},
		{name: "js parameter takes a write of its name", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096;\nfunction set(bits) { bits = 512; }\nfunction g() { crypto.generateKeyPairSync('rsa', { modulusLength: bits }); }\n", callee: "generateKeyPairSync", index: 1, property: "modulusLength", want: literals("4096")},
		{name: "js parameter takes a write of unknown value", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096;\nfunction set(bits) { bits = pick(); bits++; }\nfunction g() { crypto.a(bits); }\n", callee: "crypto//a", want: literals("4096")},
		{name: "java parameter takes a write of its name", language: javaLanguage(t), file: "A.java", source: "class A {\nprivate int keySize = 2048;\nvoid set(int keySize) { keySize = 512; keySize++; }\nvoid a1() { k.initialize(keySize); }\n}\n", callee: "initialize", want: literals("2048")},
		{name: "java setter writes the field through this", language: javaLanguage(t), file: "A.java", source: "class A {\nprivate int keySize = 2048;\nvoid set(int keySize) { this.keySize = 512; }\nvoid a1() { k.initialize(keySize); }\n}\n", callee: "initialize", want: literals("2048", "512")},
		{name: "java compound write of a field in another method", language: javaLanguage(t), file: "A.java", source: "class A {\nprivate int keySize = 2048;\nvoid grow() { keySize += 1; }\nvoid a1() { k.initialize(keySize); }\n}\n", callee: "initialize", want: none},
		{name: "go arithmetic", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\trsa.GenerateKey(rand.Reader, 1<<11)\n}\n"), callee: "GenerateKey", index: 1, want: none},
		{name: "js ternary operand with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096; bits /= 4; crypto.generateKeyPairSync('rsa', { modulusLength: flag ? bits : 2048 });\n", callee: "generateKeyPairSync", index: 1, property: "modulusLength", want: none},
		{name: "js logical operand of unknown value", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.createHash(process.env.ALG || 'sha256');\n", callee: "createHash", want: none},
		{name: "js ternary operand of a call of the file", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function pick() { return 'md5'; }\nfunction k(weak) { crypto.createHash(weak ? pick() : 'sha256'); }\n", callee: "createHash", want: none},
		{name: "js ternary of two literals", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.c(flag ? 1024 : 2048);\n", callee: "crypto//c", want: literals("1024", "2048")},
		{name: "js name of a choice with an operand of unknown value", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096; bits /= 4; const n = flag ? bits : 2048;\ncrypto.generateKeyPairSync('rsa', { modulusLength: n });\n", callee: "generateKeyPairSync", index: 1, property: "modulusLength", want: none},
		{name: "js name of a choice with a hidden operand", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const outer = 1024;\nfunction g(outer, f) { const k = f ? outer : 2048; crypto.h(k); }\n", callee: "crypto//h", want: none},
		{name: "js name of a choice that another function writes", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096;\nfunction lower(weak) { bits = weak ? pick() : 2048; }\nfunction n1() { crypto.a(bits); }\n", callee: "crypto//a", want: none},
		{name: "js name of a choice of known values", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const n = flag ? 1024 : 2048;\ncrypto.c(n);\n", callee: "crypto//c", want: literals("1024", "2048")},
		{name: "python name of a choice with an operand of unknown value", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f(big):\n    n = 1024\n    n *= 2\n    k = n if big else 4096\n    rsa.generate_private_key(65537, key_size=k)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "java name of a choice with an operand of unknown value", language: javaLanguage(t), file: "A.java", source: "class A { void r(boolean x) { int n = 1024; n *= 2; int k = x ? n : 2048; g.f(k); } }\n", callee: "g//f", want: none},
		{name: "js unary plus around a choice with an operand of unknown value", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k(flag) { let bits = 4096; bits /= 4; crypto.c(+(flag ? bits : 2048)); }\n", callee: "crypto//c", want: none},
		{name: "js unary plus around a choice of known values", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.c(+(flag ? 1024 : 2048));\n", callee: "crypto//c", want: literals("1024", "2048")},
		{name: "python unary plus around a choice with an operand of unknown value", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f(big):\n    n = 1024\n    n *= 2\n    rsa.generate_private_key(65537, key_size=+(n if big else 4096))\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "js ternary operand of a constant", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 4096;\ncrypto.generateKeyPairSync('rsa', { modulusLength: flag ? bits : 2048 });\n", callee: "generateKeyPairSync", index: 1, property: "modulusLength", want: literals("4096", "2048")},
		{name: "js ternary operand that a parameter hides", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 1024;\nfunction g(bits) { crypto.generateKeyPairSync('rsa', { modulusLength: x ? bits : 2048 }); }\n", callee: "generateKeyPairSync", index: 1, property: "modulusLength", want: none},
		{name: "js logical operand with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k(a) { let bits = 4096; bits /= 4; crypto.c(a || bits); }\n", callee: "crypto//c", want: none},
		{name: "js nullish operand with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k() { let bits = 4096; bits /= 4; crypto.c(bits ?? 2048); }\n", callee: "crypto//c", want: none},
		{name: "js nested ternary operand with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k(x, y) { let bits = 4096; bits /= 4; crypto.c(x ? (y ? bits : 1024) : 2048); }\n", callee: "crypto//c", want: none},
		{name: "js ternary operand that computes a value", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.c(x ? 1024 * 2 : 2048);\n", callee: "crypto//c", want: none},
		{name: "js name in parentheses after a comment", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k() { let bits = 4096; bits /= 4; crypto.c((/* size */ bits)); }\n", callee: "crypto//c", want: none},
		{name: "js literal in parentheses after a comment", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.createHash((/* alg */ 'md5'));\n", callee: "createHash", want: literals("'md5'")},
		{name: "python conditional operand with a compound write", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f(big):\n    n = 1024\n    n *= 2\n    rsa.generate_private_key(65537, key_size=n if big else 4096)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python conditional operand that a parameter hides", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 1024\ndef f(bits, x):\n    rsa.generate_private_key(65537, key_size=bits if x else 2048)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python conditional operand of a module name", language: pythonLanguage(t), file: "a.py", source: pyImports + "bits = 1024\ndef f(x):\n    rsa.generate_private_key(65537, key_size=bits if x else 2048)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: literals("1024", "2048")},
		{name: "python condition gives no value", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f(mode):\n    rsa.generate_private_key(65537, key_size=512 if mode == 3 else 4096)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: literals("512", "4096")},
		{name: "python or operand with a compound write", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f():\n    n = 1024\n    n *= 2\n    rsa.generate_private_key(65537, key_size=n or 2048)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "java ternary operand with a compound write", language: javaLanguage(t), file: "A.java", source: "class A { void r(boolean x) { int n = 1024; n *= 2; g.f(x ? n : 2048); } }\n", callee: "g//f", want: none},
		{name: "java ternary operand that a parameter hides", language: javaLanguage(t), file: "B.java", source: "class B {\nprivate int keySize = 1024;\nvoid s(int keySize, boolean x) { kpg.initialize(x ? keySize : 2048); }\n}\n", callee: "initialize", want: none},
		{name: "java ternary operand that computes a value", language: javaLanguage(t), file: "A.java", source: "class A { void r(boolean x) { g.f(x ? 2 * 1024 : 4096); } }\n", callee: "g//f", want: none},
		{name: "java name in parentheses with a compound write", language: javaLanguage(t), file: "A.java", source: "class A { void r() { int n = 1024; n *= 2; g.f((n)); } }\n", callee: "g//f", want: none},
		{name: "js local copy of a name with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096; bits /= 4; const n0 = bits;\ncrypto.c(n0);\n", callee: "crypto//c", want: none},
		{name: "js local copy in a function of a name with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function k() { let bits = 4096; bits /= 4; const n0 = bits; crypto.c(n0); }\n", callee: "crypto//c", want: none},
		{name: "js write of a copy of a name with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096; bits /= 4; let n0 = 1024; n0 = bits;\ncrypto.c(n0);\n", callee: "crypto//c", want: none},
		{name: "js copy of a copy of a name with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096; bits /= 4; const n0 = bits; const n1 = n0;\ncrypto.c(n1);\n", callee: "crypto//c", want: none},
		{name: "js local copy of a constant", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 4096; const n0 = bits;\ncrypto.c(n0);\n", callee: "crypto//c", want: literals("4096")},
		{name: "js local name of a literal", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const n0 = 2048;\ncrypto.c(n0);\n", callee: "crypto//c", want: literals("2048")},
		{name: "js unary plus on a name with a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096; bits /= 4;\ncrypto.c(+bits);\n", callee: "crypto//c", want: none},
		{name: "js unary plus on a literal", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.c(+4096);\n", callee: "crypto//c", want: literals("4096")},
		{name: "js unary plus on a constant", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const bits = 4096;\ncrypto.c(+bits);\n", callee: "crypto//c", want: literals("4096")},
		{name: "js sequence gives its last value", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.createHash((0, 'md5'));\n", callee: "createHash", want: literals("'md5'")},
		{name: "js name of a sequence gives its last value", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const alg = (0, 'md5');\ncrypto.createHash(alg);\n", callee: "createHash", want: literals("'md5'")},
		{name: "js sequence with a last name of a compound write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "let bits = 4096; bits /= 4;\ncrypto.c((0, bits));\n", callee: "crypto//c", want: none},
		{name: "js ternary operand of an arrow function", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.c(flag ? () => 7 : 2);\n", callee: "crypto//c", want: none},
		{name: "js ternary operand of a function expression", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.c(flag ? function () { return 7; } : 2);\n", callee: "crypto//c", want: none},
		{name: "js logical operand of an arrow function", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.c(cb || (() => 7));\n", callee: "crypto//c", want: none},
		{name: "js name of an arrow function", language: javascriptLanguage(t), file: "a.js", source: jsImports + "const h = () => 7;\ncrypto.c(h);\n", callee: "crypto//c", want: none},
		{name: "js arrow function", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.c(() => 7);\n", callee: "crypto//c", want: none},
		{name: "ts local copy through as of a name with a compound write", language: typescriptLanguage(t), file: "a.ts", source: jsImports + "let bits = 4096; bits /= 4; const n0 = bits as number;\ncrypto.c(n0);\n", callee: "crypto//c", want: none},
		{name: "ts local copy through as of a constant", language: typescriptLanguage(t), file: "a.ts", source: jsImports + "const bits = 4096; const n0 = bits as number;\ncrypto.c(n0);\n", callee: "crypto//c", want: literals("4096")},
		{name: "ts local copy of a name with a compound write", language: typescriptLanguage(t), file: "a.ts", source: jsImports + "let bits: number = 4096; bits /= 4; const n0: number = bits;\ncrypto.c(n0);\n", callee: "crypto//c", want: none},
		{name: "ts unary plus on a name with a compound write", language: typescriptLanguage(t), file: "a.ts", source: jsImports + "let bits: number = 4096; bits /= 4;\ncrypto.c(+bits);\n", callee: "crypto//c", want: none},
		{name: "ruby statements in parentheses give the last value", language: rubyLanguage(t), file: "a.rb", source: "alg = ('sha256'; 'md5')\nDigest.hexdigest(alg)\n", callee: "Digest//hexdigest", want: literals("'md5'")},
		{name: "ruby statements in parentheses as an argument give the last value", language: rubyLanguage(t), file: "a.rb", source: "Digest.hexdigest(('sha256'; 'md5'))\n", callee: "Digest//hexdigest", want: literals("'md5'")},
		{name: "ts sequence gives its last value", language: typescriptLanguage(t), file: "a.ts", source: jsImports + "crypto.createHash((0, 'md5'));\n", callee: "createHash", want: literals("'md5'")},
		{name: "ts ternary operand of an arrow function", language: typescriptLanguage(t), file: "a.ts", source: jsImports + "crypto.c(flag ? (): number => 7 : 2);\n", callee: "crypto//c", want: none},
		{name: "java local copy of a name with a compound write", language: javaLanguage(t), file: "A.java", source: "class A { void r() { int n = 1024; n *= 2; int m = n; g.f(m); } }\n", callee: "g//f", want: none},
		{name: "java write of a copy of a name with a compound write", language: javaLanguage(t), file: "A.java", source: "class A { void r() { int n = 1024; n *= 2; int m = 512; m = n; g.f(m); } }\n", callee: "g//f", want: none},
		{name: "java local copy of a name", language: javaLanguage(t), file: "A.java", source: "class A { void r() { int n = 1024; int m = n; g.f(m); } }\n", callee: "g//f", want: literals("1024")},
		{name: "java unary plus on a name with a compound write", language: javaLanguage(t), file: "A.java", source: "class A { void r() { int n = 1024; n *= 2; g.f(+n); } }\n", callee: "g//f", want: none},
		{name: "java ternary operand of a lambda", language: javaLanguage(t), file: "A.java", source: "class A { void r(boolean x) { g.f(x ? () -> 7 : 2); } }\n", callee: "g//f", want: none},
		{name: "python local copy of a name with a compound write", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f():\n    bits = 1024\n    bits *= 2\n    n0 = bits\n    rsa.generate_private_key(65537, key_size=n0)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python local copy of a name", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f():\n    bits = 2048\n    n0 = bits\n    rsa.generate_private_key(65537, key_size=n0)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: literals("2048")},
		{name: "python unary plus on a name with a compound write", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f():\n    bits = 1024\n    bits *= 2\n    rsa.generate_private_key(65537, key_size=+bits)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python name of a lambda", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f():\n    h = lambda: 7\n    rsa.generate_private_key(65537, key_size=h)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python conditional operand of a lambda", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f(x):\n    rsa.generate_private_key(65537, key_size=(lambda: 7) if x else 2)\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "python or operand of a lambda", language: pythonLanguage(t), file: "a.py", source: pyImports + "def f(cb):\n    rsa.generate_private_key(65537, key_size=cb or (lambda: 7))\n", callee: "generate_private_key", index: -1, keyword: "key_size", want: none},
		{name: "go local copy of a name with a compound write", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tbits := 1024\n\tbits *= 2\n\tn0 := bits\n\trsa.GenerateKey(rand.Reader, n0)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//bits"}}},
		{name: "go local copy of a name", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tbits := 2048\n\tn0 := bits\n\trsa.GenerateKey(rand.Reader, n0)\n}\n"), callee: "GenerateKey", index: 1, want: literals("2048")},
		{name: "go unary plus on a name with a compound write", language: goLanguage(t), file: "a.go", source: goFile(goImports, "func f() {\n\tbits := 1024\n\tbits *= 2\n\trsa.GenerateKey(rand.Reader, +bits)\n}\n"), callee: "GenerateKey", index: 1, want: []ArgumentValue{{Namespace: "a.go//f//bits"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			argument, ok := FindArgument(argumentsOf(t, cg, tc.callee), tc.index, tc.keyword)
			require.True(t, ok)
			if tc.property != "" {
				argument, ok = argument.Property(tc.property)
				require.True(t, ok)
			}
			assert.Equal(t, tc.want, argument.Values)
		})
	}
}

func TestStaleObjectGivesNoProperty(t *testing.T) {
	const jsImports = "const crypto = require('crypto');\n"
	cases := []struct {
		name     string
		language core.Language
		file     string
		source   string
		callee   string
		index    int
		want     []CallArgument
	}{
		{name: "js write to a member", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j() { const o = { modulusLength: 2048 }; o.modulusLength = 1024; crypto.generateKeyPairSync('rsa', o); }\n", callee: "generateKeyPairSync", index: 1},
		{name: "js write to a nested member", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j() { const o = { modulusLength: 2048 }; o.x.modulusLength = 1; crypto.generateKeyPairSync('rsa', o); }\n", callee: "generateKeyPairSync", index: 1},
		{name: "js write to a subscript", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j() { const o = { modulusLength: 2048 }; o['modulusLength'] = 512; crypto.generateKeyPairSync('rsa', o); }\n", callee: "generateKeyPairSync", index: 1},
		{name: "js write of no object", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j() { let o = { modulusLength: 2048 }; o = load(); crypto.generateKeyPairSync('rsa', o); }\n", callee: "generateKeyPairSync", index: 1},
		{name: "js unknown spread after a key", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j(override) { crypto.generateKeyPairSync('rsa', { modulusLength: 4096, ...override }); }\n", callee: "generateKeyPairSync", index: 1, want: []CallArgument{}},
		{name: "python write to a subscript", language: pythonLanguage(t), file: "a.py", source: "import jwt\ndef f(p, k):\n    o = {\"algorithm\": \"HS256\"}\n    o[\"algorithm\"] = \"none\"\n    jwt.encode(p, k, o)\n", callee: "jwt//encode", index: 2},
		{name: "js compound write to a member", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j() { const opts = { modulusLength: 4096 }; opts.modulusLength /= 4; crypto.generateKeyPairSync('rsa', opts); }\n", callee: "generateKeyPairSync", index: 1},
		{name: "js increment of a subscript", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j() { const opts = { modulusLength: 4096 }; opts['modulusLength']++; crypto.generateKeyPairSync('rsa', opts); }\n", callee: "generateKeyPairSync", index: 1},
		{name: "python compound write to a subscript", language: pythonLanguage(t), file: "a.py", source: "import jwt\ndef f(p, k):\n    o = {\"exp\": 60}\n    o[\"exp\"] += 1\n    jwt.encode(p, k, o)\n", callee: "jwt//encode", index: 2},
		{name: "js computed key after a key", language: javascriptLanguage(t), file: "a.js", source: jsImports + "crypto.generateKeyPairSync('rsa', { modulusLength: 4096, ['modulusLength']: 1024 });\n", callee: "generateKeyPairSync", index: 1, want: []CallArgument{}},
		{name: "python name key after a key", language: pythonLanguage(t), file: "a.py", source: "import jwt\ndef f(p, k, key_var):\n    jwt.encode(p, k, {\"k\": 1, key_var: 2})\n", callee: "jwt//encode", index: 2, want: []CallArgument{}},
		{name: "js destructuring write", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j(options) { let opts = { modulusLength: 4096 }; [opts] = options; crypto.generateKeyPairSync('ec', opts); }\n", callee: "generateKeyPairSync", index: 1},
		{name: "js for of with no declaration", language: javascriptLanguage(t), file: "a.js", source: jsImports + "function j(list) { let opts = { modulusLength: 4096 }; for (opts of list) {} crypto.generateKeyPairSync('ec', opts); }\n", callee: "generateKeyPairSync", index: 1},
		{name: "python tuple write", language: pythonLanguage(t), file: "a.py", source: "import jwt\ndef f(p, k):\n    opts = {\"algorithm\": \"HS256\"}\n    opts, x = load()\n    jwt.encode(p, k, opts)\n", callee: "jwt//encode", index: 2},
		{name: "python for target", language: pythonLanguage(t), file: "a.py", source: "import jwt\ndef f(p, k, xs):\n    opts = {\"algorithm\": \"HS256\"}\n    for opts in xs:\n        pass\n    jwt.encode(p, k, opts)\n", callee: "jwt//encode", index: 2},
		{name: "python write of no object", language: pythonLanguage(t), file: "a.py", source: "import jwt\ndef f(p, k):\n    o = {\"algorithm\": \"HS256\"}\n    o = load()\n    jwt.encode(p, k, o)\n", callee: "jwt//encode", index: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := buildAndClose(t, tc.language, tc.file, tc.source)
			args := argumentsOf(t, cg, tc.callee)
			require.Greater(t, len(args), tc.index)
			assert.Equal(t, tc.want, args[tc.index].Properties)
		})
	}
}

func TestSignatureMatchingWarnsOnlyForALimitThatCutsEdges(t *testing.T) {
	cases := []struct {
		name  string
		kinds []TruncationKind
		want  bool
	}{
		{name: "no limit"},
		{name: "values only", kinds: []TruncationKind{TruncationLocalValues}},
		{name: "nodes", kinds: []TruncationKind{TruncationLocalValues, TruncationNodes}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cg := &CallGraph{}
			for _, kind := range tc.kinds {
				cg.truncate(kind, "a.go", nil)
			}
			assert.Equal(t, tc.want, cg.cutsEdges())
		})
	}
}

func TestDfsResultItemJSONHasNoEmptyReceiverTypes(t *testing.T) {
	encoded, err := json.Marshal(DfsResultItem{Namespace: "a"})
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "ReceiverTypes")
	encoded, err = json.Marshal(DfsResultItem{Namespace: "a", ReceiverTypes: []string{"java//security//KeyPairGenerator"}})
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"ReceiverTypes":["java//security//KeyPairGenerator"]`)
}
