package ebay

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsOrderError(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{ErrInvalidOrderID, true},
		{ErrOrderNotFound, true},
		{ErrUnsupportedOrder, true},
		{ErrUnexpectedResponse, true},
		{&APIError{StatusCode: 400}, true},
		{&APIError{StatusCode: 410}, true},
		{&APIError{StatusCode: 403}, false},
		{&APIError{StatusCode: 307}, false},
		{&APIError{StatusCode: 503}, false},
		{ErrAuthRequired, false},
		{ErrCaptcha, false},
		{ErrDailyLimit, false},
		{ErrRateLimited, false},
		{errors.New("connection reset"), false},
	} {
		if got := IsOrderError(fmt.Errorf("get order: %w", tt.err)); got != tt.want {
			t.Errorf("IsOrderError(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
	if IsOrderError(nil) {
		t.Error("IsOrderError(nil) = true")
	}
}

func TestOrderSummaryCanceled(t *testing.T) {
	for status, want := range map[string]bool{
		"Canceled": true, " order cancelled ": true, "Cancelled": true, "Order canceled": true,
		"Cancellation requested": false, "Partially canceled": false, "Delivered": false, "": false,
	} {
		if got := (OrderSummary{Status: status}).Canceled(); got != want {
			t.Errorf("Canceled() with status %q = %v, want %v", status, got, want)
		}
	}
}

func TestOrderURL(t *testing.T) {
	if got, want := OrderURL("00-00000-00001"), "https://order.ebay.com/ord/show?orderId=00-00000-00001"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestGetOrderInvalidID(t *testing.T) {
	if _, err := (&Client{}).GetOrder(t.Context(), "x"); !errors.Is(err, ErrInvalidOrderID) {
		t.Errorf("got %v", err)
	}
}

func TestValidOrderID(t *testing.T) {
	for id, want := range map[string]bool{
		"00-00000-00001": true, "0000000000-0000000000001": true,
		"": false, "00000": false, "00-00000-": false, "00-00000-00001&x=1": false, "../00-1": false, "00-1\n": false,
	} {
		if got := ValidOrderID(id); got != want {
			t.Errorf("ValidOrderID(%q) = %v, want %v", id, got, want)
		}
	}
}
