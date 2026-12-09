package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDisabledDemoPayments(t *testing.T) {
	handler := NewPaymentHandler(nil, false)
	tests := []struct {
		name, method, path string
		handle             http.HandlerFunc
	}{
		{"init", http.MethodPost, "/api/v1/payments/init", handler.InitiatePayment},
		{"checkout", http.MethodGet, "/payments/sbp/checkout/1", handler.ConfirmPayment},
		{"confirm", http.MethodPost, "/payments/sbp/confirm/1", handler.ConfirmPayment},
		{"done", http.MethodGet, "/payments/sbp/done", handler.PaymentDone},
		{"webhook", http.MethodPost, "/api/v1/payments/webhook", handler.WebhookHandler},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			tt.handle(response, httptest.NewRequest(tt.method, tt.path, nil))
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
			}
		})
	}
}
