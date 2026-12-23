package blood

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseDeclarations(t *testing.T) {
	source := []byte(`
namespace app.first
@pkg.make(pkg.Trait)
pub fn run<T: pkg.Bound>(fake: u64) -> pkg.Result<pkg.Arg>
  needs { pkg.Clock, pkg.Store } fails { pkg.Error } {
    let .Some(value) = helper() else { return }
    let row = pkg.Row<pkg.Arg>.new(value)
    let _ = fake.field
    let _ = "ignored.symbol, ${pkg.label}, $message"
    let _ = r#"ignored.raw"#
    // ignored.comment()
    row.field
}
namespace app.r#test
prop "returns a value" { assert helper() }
priv fn sample.value() { helper() }
`)
	items, err := parseDeclarations(source)
	require.NoError(t, err)
	require.Len(t, items, 3)
	require.Equal(t, "app.first", items[0].namespace)
	require.Equal(t, "run", items[0].name)
	require.ElementsMatch(t, []string{
		"pkg.make", "pkg.Trait", "pkg.Bound", "pkg.Result", "pkg.Arg", "pkg.Clock",
		"pkg.Store", "pkg.Error", "helper", "pkg.Row.new", "pkg.label", "message",
	}, items[0].refs)
	require.True(t, items[1].test)
	require.Equal(t, "app.test", items[1].namespace)
	require.Equal(t, []string{"helper"}, items[1].refs)
	require.True(t, items[2].private)
	require.Equal(t, "sample.value", items[2].name)
}

func TestIsTestFile(t *testing.T) {
	provider := Provider{}
	for _, path := range []string{"tests.blood", "lib_tests.blood", "lib_test.blood", "lib_spec.blood", "tests/helpers.blood"} {
		require.True(t, provider.IsTestFile(path, nil), path)
	}
	for _, path := range []string{"src/lib.blood", "tests/package.blood", "tests/workspace.blood", "tests/lib.go"} {
		require.False(t, provider.IsTestFile(path, nil), path)
	}
	for _, source := range []string{`test "runs" { assert true }`, `prop "runs" { assert true }`} {
		require.True(t, provider.IsTestFile("src/lib.blood", func(string) ([]byte, error) {
			return []byte(source), nil
		}))
	}
	require.False(t, provider.IsTestFile("src/lib.blood", func(string) ([]byte, error) {
		return []byte(`// test "comment" {}
fn label() -> str { r#"prop "string" {}"# }`), nil
	}))
}
