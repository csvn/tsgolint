package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/microsoft/typescript-go/shim/ast"
	"github.com/microsoft/typescript-go/shim/bundled"
	"github.com/microsoft/typescript-go/shim/tspath"
	"github.com/microsoft/typescript-go/shim/vfs/cachedvfs"
	"github.com/microsoft/typescript-go/shim/vfs/osvfs"
	"github.com/typescript-eslint/tsgolint/internal/diagnostic"
	"github.com/typescript-eslint/tsgolint/internal/linter"
	"github.com/typescript-eslint/tsgolint/internal/rule"
	"github.com/typescript-eslint/tsgolint/internal/rules/await_thenable"
	"github.com/typescript-eslint/tsgolint/internal/utils"
)

// generateAwaitHeavySource builds a TypeScript source string containing many
// `await` expressions. Each function awaits the same parameter repeatedly, so
// GetTypeAtLocation returns the same interned *checker.Type for every await —
// exactly the pattern the await-thenable memo cache targets.
func generateAwaitHeavySource(functions, awaitsPerFunction int) string {
	var sb strings.Builder
	for f := range functions {
		fmt.Fprintf(&sb, "export async function fn%d(p: Promise<number>): Promise<void> {\n", f)
		for range awaitsPerFunction {
			sb.WriteString("  await p;\n")
		}
		sb.WriteString("}\n")
	}
	return sb.String()
}

// BenchmarkAwaitThenable isolates the await-thenable rule over an await-heavy
// synthetic file. It is a temporary micro-benchmark for evaluating the
// NeedsToBeAwaited memoization; run it on the baseline and patched revisions
// and compare with benchstat.
func BenchmarkAwaitThenable(b *testing.B) {
	b.ReportAllocs()

	dir := b.TempDir()
	if err := os.WriteFile(
		filepath.Join(dir, "tsconfig.json"),
		[]byte(`{"compilerOptions":{"strict":true,"target":"ESNext","module":"ESNext","lib":["ESNext"]},"include":["index.ts"]}`),
		0o644,
	); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, "index.ts"),
		[]byte(generateAwaitHeavySource(200, 50)),
		0o644,
	); err != nil {
		b.Fatal(err)
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := utils.CreateCompilerHost(dir, fs)

	program, diags, err := utils.CreateProgram(false, fs, dir, filepath.Join(dir, "tsconfig.json"), host, false)
	if err != nil {
		b.Fatal("failed to create program:", err)
	}
	if len(diags) > 0 {
		b.Fatal("tsconfig diagnostics:", diags[0].Description)
	}

	var files []*ast.SourceFile
	prefix := string(tspath.ToPath("", dir, fs.UseCaseSensitiveFileNames()).EnsureTrailingDirectorySeparator())
	for _, sf := range program.SourceFiles() {
		if strings.HasPrefix(string(sf.Path()), prefix) {
			files = append(files, sf)
		}
	}
	if len(files) == 0 {
		b.Fatal("no source files found in generated directory")
	}

	getRulesForFile := func(_ *ast.SourceFile) []linter.ConfiguredRule {
		return []linter.ConfiguredRule{{
			Name: await_thenable.AwaitThenableRule.Name,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return await_thenable.AwaitThenableRule.Run(ctx, nil)
			},
		}}
	}

	run := func() {
		var diagnosticCount int64
		if err := linter.RunLinterOnProgram(linter.RunLinterOnProgramOptions{
			LogLevel:             utils.LogLevelNormal,
			Program:              program,
			Files:                files,
			Workers:              1,
			GetRulesForFile:      getRulesForFile,
			OnDiagnostic:         func(_ rule.RuleDiagnostic) { atomic.AddInt64(&diagnosticCount, 1) },
			OnInternalDiagnostic: func(_ diagnostic.Internal) {},
		}); err != nil {
			b.Fatal("linter failed:", err)
		}
	}

	// Warm up type resolution so the benchmark measures steady-state rule cost.
	run()

	b.ResetTimer()
	for b.Loop() {
		run()
	}
}
