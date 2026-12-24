package services

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

const showOutput = `Id=nginx.service
LoadState=loaded
ActiveState=active

Id=laravel-worker.service
LoadState=loaded
ActiveState=failed

Id=nosuch.service
LoadState=not-found
ActiveState=inactive
`

func TestActive(t *testing.T) {
	var gotArgs []string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		gotArgs = args
		return []byte(showOutput), nil
	}
	got, err := Active(context.Background(), run, []string{"nginx", "laravel-worker", "nosuch"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []bool{true, false, false}) {
		t.Errorf("got %v", got)
	}
	if gotArgs[len(gotArgs)-4] != "--" {
		t.Errorf("unit names must follow --: %v", gotArgs)
	}
}

func TestActiveErrors(t *testing.T) {
	fail := func(context.Context, ...string) ([]byte, error) { return nil, errors.New("boom") }
	if _, err := Active(context.Background(), fail, []string{"nginx"}); err == nil {
		t.Error("runner error should be returned")
	}
	short := func(context.Context, ...string) ([]byte, error) { return []byte("Id=a\nActiveState=active\n"), nil }
	if _, err := Active(context.Background(), short, []string{"a", "b"}); err == nil {
		t.Error("unit count mismatch should fail")
	}
	got, err := Active(context.Background(), fail, nil)
	if err != nil || got != nil {
		t.Error("no names should not run systemctl")
	}
}
