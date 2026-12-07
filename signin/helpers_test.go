package signin

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func equal(t *testing.T, want, got any, context ...any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("got %v, want %v %s", got, want, fmt.Sprint(context...))
	}
}

func noError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func errorIs(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got error %v, want %v", err, want)
	}
}

func errorContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got error %v, want one that contains %q", err, want)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
