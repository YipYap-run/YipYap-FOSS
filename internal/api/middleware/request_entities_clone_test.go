package middleware

import (
	"reflect"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func withEveryPointerSet[T any](t *testing.T) T {
	t.Helper()
	var v T
	rv := reflect.ValueOf(&v).Elem()
	for i := range rv.NumField() {
		field := rv.Field(i)
		switch field.Kind() {
		case reflect.Pointer:
			field.Set(reflect.New(field.Type().Elem()))
		case reflect.Slice, reflect.Map, reflect.Interface, reflect.Chan, reflect.Func:
			t.Fatalf("%s.%s is a %s; teach the request memo to copy it", rv.Type().Name(), rv.Type().Field(i).Name, field.Kind())
		}
	}
	return v
}

func assertNoSharedPointers[T any](t *testing.T, original, cloned T) {
	t.Helper()
	ov, cv := reflect.ValueOf(original), reflect.ValueOf(cloned)
	for i := range ov.NumField() {
		if ov.Field(i).Kind() == reflect.Pointer && ov.Field(i).Pointer() == cv.Field(i).Pointer() {
			t.Errorf("%s.%s is shared between the memo and its copy", ov.Type().Name(), ov.Type().Field(i).Name)
		}
	}
}

func TestMemoCopiesEveryPointerField(t *testing.T) {
	user := withEveryPointerSet[domain.User](t)
	assertNoSharedPointers(t, user, cloneUser(user))
	org := withEveryPointerSet[domain.Org](t)
	assertNoSharedPointers(t, org, cloneOrg(org))
	if cloneTime(nil) != nil {
		t.Fatal("cloning a nil time returned a value")
	}
	at := time.Now()
	if got := cloneTime(&at); got == &at || !got.Equal(at) {
		t.Fatalf("cloneTime(%v) = %v", at, got)
	}
}
