package server

import (
	"errors"
	"testing"
)

type fakeRetryPolicy struct{ retry bool }

func (f fakeRetryPolicy) Retryable(error) bool { return f.retry }

func TestRetryPolicyDefaultMatchesLegacy(t *testing.T) {
	le := &LLMError{Retryable: true}
	if got, want := (defaultRetryPolicy{}).Retryable(le), retryableErr(le); got != want {
		t.Fatalf("默认策略=%v want %v", got, want)
	}
	if (defaultRetryPolicy{}).Retryable(errors.New("x")) {
		t.Fatal("普通 error 不应可重试")
	}
}

func TestRetryPolicyReplaceable(t *testing.T) {
	s := &Server{retry: fakeRetryPolicy{retry: true}}
	if !s.retryPolicy().Retryable(errors.New("x")) {
		t.Fatal("注入策略未生效")
	}
	if _, ok := (&Server{}).retryPolicy().(defaultRetryPolicy); !ok {
		t.Fatal("未注入时必须回落 defaultRetryPolicy")
	}
}
