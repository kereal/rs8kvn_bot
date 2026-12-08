package admin

import (
	"net/http"

	"github.com/kereal/rs8kvn_bot/internal/database"
)

// PaymentConfig is a snapshot of the active payment mode. The source of truth
// is the same as for the bot: config.Config (PAYMENT_ENABLED/PAYMENT_PROVIDER).
// The panel only reads it: SetPaymentConfig is called by the integrator at
// startup, there is no second settings storage.
type PaymentConfig struct {
	Provider string
	Enabled  bool
}

// paymentConfigResponse contains only safe fields: no keys, no webhook secrets,
// no Stars credentials.
type paymentConfigResponse struct {
	Provider            string   `json:"provider"`
	Enabled             bool     `json:"enabled"`
	SupportedCurrencies []string `json:"supported_currencies"`
}

// providerSupportedCurrencies is a provider domain rule, not a setting:
// Telegram Stars accepts only XTR (order_stars.go), Platega — fiat
// (order_platega.go rejects XTR). The panel warns about an incompatible
// product currency based on this list, but does not block creation.
var providerSupportedCurrencies = map[string][]string{
	database.PaymentProviderTelegramStars: {"XTR"},
	database.PaymentProviderPlatega:       {"RUB", "USD", "EUR"},
}

func (s *Server) handlePaymentConfig(w http.ResponseWriter, _ *http.Request) {
	currencies := providerSupportedCurrencies[s.payment.Provider]
	// An empty list is returned as [], not null: the panel iterates over it.
	if currencies == nil {
		currencies = []string{}
	}

	writeJSON(w, http.StatusOK, paymentConfigResponse{
		Provider:            s.payment.Provider,
		Enabled:             s.payment.Enabled,
		SupportedCurrencies: currencies,
	})
}
