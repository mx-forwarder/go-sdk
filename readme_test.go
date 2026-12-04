package mxforwarder_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Fragments run inside a function that already has these in scope.
const fragmentPreamble = `package readme

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"time"

	mxforwarder "github.com/mx-forwarder/go-sdk"
)

var (
	_ = errors.As
	_ = fmt.Println
	_ = io.ReadAll
	_ = log.Fatal
	_ = http.HandleFunc
	_ = os.Getenv
	_ = regexp.MustCompile
	_ = time.Second
)

func triggerSignup(string) {}

func fragment(ctx context.Context, mxf *mxforwarder.Client, inbox *mxforwarder.Inbox, email *mxforwarder.Email,
	filters mxforwarder.Filters, tag string, rawMessage []byte, err error) {
	{ // a fresh scope: snippets declare their own variables with :=
`

var goBlock = regexp.MustCompile("(?s)```go\n(.*?)```")

// TestReadmeCompiles type-checks every Go block of README.md and the doc.go quick start.
func TestReadmeCompiles(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	var blocks []string
	for _, m := range goBlock.FindAllStringSubmatch(string(readme), -1) {
		blocks = append(blocks, m[1])
	}
	blocks = append(blocks, docQuickStart(t))
	if len(blocks) < 5 {
		t.Fatalf("found only %d Go blocks", len(blocks))
	}
	// One importer for all blocks: type-checking net/http from source is slow.
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil)
	for i, block := range blocks {
		src := fragmentPreamble + block + "\n}}\n"
		if strings.Contains(block, "\nfunc ") || strings.HasPrefix(block, "import") {
			src = "package readme\n\n" + block + "\nfunc triggerSignup(string) {}\n"
		}
		file, err := parser.ParseFile(fset, "block.go", src, 0)
		if err != nil {
			t.Errorf("block %d does not parse: %v\n%s", i+1, err, block)
			continue
		}
		var errs []string
		conf := types.Config{
			Importer: imp,
			Error: func(e error) {
				// Fragments show values without using them.
				if msg := e.Error(); !strings.Contains(msg, "declared and not used") && !strings.Contains(msg, "is not used") {
					errs = append(errs, msg)
				}
			},
		}
		_, _ = conf.Check("readme", fset, []*ast.File{file}, nil)
		if len(errs) > 0 {
			t.Errorf("block %d does not compile:\n%s\n---\n%s", i+1, strings.Join(errs, "\n"), block)
		}
	}
}

func docQuickStart(t *testing.T) string {
	doc, err := os.ReadFile("doc.go")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(doc), "\n") {
		if code, ok := strings.CutPrefix(line, "//\t"); ok {
			lines = append(lines, code)
		}
	}
	return strings.Join(lines, "\n")
}
