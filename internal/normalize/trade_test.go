package normalize

import "testing"

// A stock trade names a company; it is not a purchase from that company.
func TestS18a_StockTradesAreNotTheCompanysMerchant(t *testing.T) {
	for _, d := range []string{"YOU SOLD MCDONALD S CORP (MCD) (Cash)", "YOU BOUGHT MCDONALD S CORP (MCD) (Cash)", "REINVESTMENT MCDONALD S CORP (MCD) (Cash)"} {
		if c := Clean(d); c.Key != TradeKey {
			t.Errorf("%q -> %q", d, c.Key)
		}
		if _, _, ok := LookupMerchant(d); ok {
			t.Errorf("%q matched the merchant directory", d)
		}
	}
	d := "Withdrawal Master Money MCDONALDS 25906 216 COIT RD PLANO TX Date 09/20/26"
	if _, canonical, ok := LookupMerchant(d); !ok || canonical != "McDonald's" || IsTrade(d) {
		t.Errorf("a real purchase still matches: %q %v", canonical, ok)
	}
}
