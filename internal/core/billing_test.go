package core

import "testing"

func TestOnlyDeclaredBillingIsAccepted(t *testing.T) {
	for _, b := range []Billing{BillingSubscription, BillingAPIKey, BillingNone} {
		if err := CheckBilling(ProviderInfo{Name: "a", Billing: b}); err != nil {
			t.Errorf("%s: %v", b, err)
		}
	}
	for _, b := range []Billing{"", "free"} {
		if err := CheckBilling(ProviderInfo{Name: "a", Billing: b}); !IsKind(err, KindInvalid) {
			t.Errorf("%q accepted: %v", b, err)
		}
	}
}

func TestTakeoverNeverCrossesFromASubscriptionToAKey(t *testing.T) {
	sub, api, free := BillingSubscription, BillingAPIKey, BillingNone
	for _, tc := range []struct {
		list []Billing
		ok   bool
	}{
		{nil, true}, {[]Billing{sub}, true}, {[]Billing{sub, sub}, true},
		{[]Billing{api, api}, true}, {[]Billing{sub, free}, true}, {[]Billing{free, api}, true},
		{[]Billing{sub, api}, false}, {[]Billing{api, sub}, false},
		{[]Billing{sub, free, api}, false},
	} {
		var infos []ProviderInfo
		for _, b := range tc.list {
			infos = append(infos, ProviderInfo{Name: string(b), Billing: b})
		}
		if err := CheckTakeover(infos); (err == nil) != tc.ok {
			t.Errorf("%v: %v", tc.list, err)
		}
	}
}
