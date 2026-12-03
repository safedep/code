package callgraph

import (
	"encoding/json"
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
			name:    "product of a literal and a constant of an import",
			imports: "\t\"time\"\n",
			body:    "func main() {\n\ttime.Sleep(5 * time.Second)\n}\n",
			callee:  "time//Sleep",
			want:    []CallArgument{{Values: []ArgumentValue{literalValue("5"), {Namespace: "time//Second"}}}},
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
