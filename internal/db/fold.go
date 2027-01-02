package db

import (
	"database/sql/driver"
	"strings"

	"modernc.org/sqlite"
)

// Letters people type interchangeably in Arabic, position for position, and
// the marks that are dropped. Postgres gets the same lists in translate().
const (
	foldFrom = "أإآٱةىؤئ"
	foldTo   = "ااااهيوي"
	foldDrop = "\u064B\u064C\u064D\u064E\u064F\u0650\u0651\u0652\u0670\u0640"
)

var foldReplacer = func() *strings.Replacer {
	var pairs []string
	to := []rune(foldTo)
	for i, r := range []rune(foldFrom) {
		pairs = append(pairs, string(r), string(to[i]))
	}
	for _, r := range foldDrop {
		pairs = append(pairs, string(r), "")
	}
	return strings.NewReplacer(pairs...)
}()

// FoldText lowercases s and folds Arabic letter variants, so that "إشتراك"
// and "اشتراك" compare equal.
func FoldText(s string) string { return foldReplacer.Replace(strings.ToLower(s)) }

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("hollr_fold", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch v := args[0].(type) {
		case string:
			return FoldText(v), nil
		case []byte:
			return FoldText(string(v)), nil
		}
		return args[0], nil
	})
}
