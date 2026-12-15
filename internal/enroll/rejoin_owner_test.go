package enroll

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ADR-0248 (ut-docs#7913): an owner rejoin code makes the installing device
// the same till again. The cloud stub follows the cross-repo CONTRACT
// (design 3.4): 409 rejoin_confirm_required first, then, with
// rejoin_device_id, a 200 whose data.device_id and data.rejoined name the
// target.

const rejoinTarget = "till-the-old-tablet"

func rejoinConfirmStep() pairStep {
	return pairStep{status: 409, code: rejoinConfirmRequiredCode, raw: `{"data":{"till":{"device_id":"` + rejoinTarget +
		`","name":"Tablet","role":"primary","main_till":true,"last_seen":"2026-11-26T10:00:00Z"},` +
		`"store":{"name":"Cloud Cafe","country":"GB","currency":"GBP","catalog_master":"cloud","had_main_till":true}},` +
		`"error":{"code":"rejoin_confirm_required","message":"x"}}`}
}

func rejoinAnswer(deviceID string, rejoined map[string]any) pairStep {
	ans := map[string]any{"store_id": pairStore, "merchant_id": pairMerchant, "device_id": deviceID, "device_token": pairToken,
		"store": map[string]any{"name": "Cloud Cafe", "had_main_till": true, "receipt_prefix": "A-"}}
	if rejoined != nil {
		ans["rejoined"] = rejoined
	}
	return pairStep{answer: ans}
}

func tabletIdentity() map[string]any {
	return map[string]any{"device_id": rejoinTarget, "name": "Tablet", "role": "primary", "main_till": true}
}

func TestPairUnconfirmedRejoinCodeAsksForConfirmAndChangesNothing(t *testing.T) {
	c := newRejoinCloud(t, rejoinConfirmStep())
	c.rejoin = "" // no same-device attempt first: one request, the code's own answer
	kv, cfg := bootRejoin(t, c, false, pairOldStore)

	_, err := Pair(context.Background(), cfg, kv, pairCode)
	var rc *RejoinConfirmError
	if !errors.As(err, &rc) {
		t.Fatalf("err = %v, want *RejoinConfirmError", err)
	}
	if rc.Till.DeviceID != rejoinTarget || rc.Till.Name != "Tablet" || rc.Till.Role != "primary" || !rc.Till.MainTill ||
		rc.Store == nil || rc.Store.Name != "Cloud Cafe" || !rc.Store.HadMainTill {
		t.Fatalf("confirm = %+v store=%+v", rc.Till, rc.Store)
	}
	if _, sent := c.sent()[0]["rejoin_device_id"]; sent {
		t.Fatal("the unconfirmed request already sent rejoin_device_id")
	}
	assertIdentityUntouched(t, kv, cfg)
}

func TestPairRejoinTakesTheCloudsIdentity(t *testing.T) {
	c := newRejoinCloud(t, rejoinAnswer(rejoinTarget, tabletIdentity()))
	kv, cfg := bootRejoin(t, c, false, pairOldStore)

	if _, err := PairRejoin(context.Background(), cfg, kv, pairCode, rejoinTarget); err != nil {
		t.Fatalf("PairRejoin: %v", err)
	}
	body := c.sent()
	if len(body) != 1 {
		t.Fatalf("requests = %d, want exactly one", len(body))
	}
	b := body[0]
	if b["rejoin_device_id"] != rejoinTarget {
		t.Fatalf("rejoin_device_id = %v", b["rejoin_device_id"])
	}
	if id, _ := b["device_id"].(string); id == rejoinTarget || id == pairOldDev || !strings.HasPrefix(id, "till-") {
		t.Fatalf("request device_id = %q, want a fresh id", id)
	}
	if _, ok := b["approval_key"].(map[string]any); !ok {
		t.Fatalf("a takeover must carry this install's approval key: %v", b)
	}
	ro, ok := b["release_old"].(map[string]any)
	if !ok || ro["device_id"] != pairOldDev {
		t.Fatalf("release_old = %v, want the proof of the old id", b["release_old"])
	}
	// The cloud takes the proof of the old identity from the bearer: this install's current token.
	if auths := c.authorizations(); len(auths) != 1 || auths[0] != "Bearer "+pairOldToken {
		t.Fatalf("Authorization = %q, want the old install's current token as the bearer", auths)
	}
	if _, plain := b["rejoin"]; plain {
		t.Fatal("the same-device block must not be sent with a takeover")
	}
	if kv.get(keyDeviceID) != rejoinTarget || kv.get(keyDeviceRegistered) != rejoinTarget {
		t.Fatalf("device id = %q registered = %q, want the cloud's %q", kv.get(keyDeviceID), kv.get(keyDeviceRegistered), rejoinTarget)
	}
	if kv.get(keyToken) != pairToken || kv.get(keyStoreID) != pairStore {
		t.Fatalf("token=%q store=%q", kv.get(keyToken), kv.get(keyStoreID))
	}
	if kv.get(keyTillName) != "Tablet" {
		t.Fatalf("till.name = %q, the cloud's row name wins", kv.get(keyTillName))
	}
	if got := Effective(cfg).Marketplace.DeviceID; got != rejoinTarget {
		t.Fatalf("effective device = %q", got)
	}
}

func TestPairRejoinGuardAcceptsOnlyAConfirmedMatchingAnswer(t *testing.T) {
	other := map[string]any{"device_id": "till-other", "name": "X", "role": "primary", "main_till": true}
	for name, step := range map[string]pairStep{
		"no rejoined block":      rejoinAnswer(rejoinTarget, nil),
		"answer names no device": rejoinAnswer("", tabletIdentity()),
		"data.device_id other":   rejoinAnswer("till-other", tabletIdentity()),
		"rejoined names other":   rejoinAnswer(rejoinTarget, other),
		"both other":             rejoinAnswer("till-other", other),
	} {
		t.Run(name, func(t *testing.T) {
			c := newRejoinCloud(t, step)
			kv, cfg := bootRejoin(t, c, false, pairOldStore)
			_, err := PairRejoin(context.Background(), cfg, kv, pairCode, rejoinTarget)
			if err == nil || !errors.Is(err, errPairAnswerRejected) {
				t.Fatalf("err = %v, want errPairAnswerRejected", err)
			}
			assertIdentityUntouched(t, kv, cfg)
			if v := kv.get(keyTillName); v != "Front counter" {
				t.Fatalf("till.name = %q changed", v)
			}
		})
	}
}

func TestPairUnconfirmedNeverAcceptsAnotherDevicesAnswer(t *testing.T) {
	// ADR-0222 s5 stays: without the operator's confirm a rejoined answer for
	// another id is refused, not adopted.
	c := newRejoinCloud(t, rejoinAnswer(rejoinTarget, tabletIdentity()))
	c.rejoin = ""
	kv, cfg := bootRejoin(t, c, false, pairOldStore)
	_, err := Pair(context.Background(), cfg, kv, pairCode)
	if err == nil || !errors.Is(err, errPairAnswerRejected) {
		t.Fatalf("err = %v, want errPairAnswerRejected", err)
	}
	assertIdentityUntouched(t, kv, cfg)
}

func TestPairRejoinRefusalsLeaveTheTillAsItWas(t *testing.T) {
	for _, code := range []string{"rejoin_target_changed", "rejoin_till_online", "rejoin_needs_key", "rejoin_role_conflict"} {
		c := newRejoinCloud(t, pairStep{status: 409, code: code})
		kv, cfg := bootRejoin(t, c, false, pairOldStore)
		_, err := PairRejoin(context.Background(), cfg, kv, pairCode, rejoinTarget)
		var he *RegisterHTTPError
		if !errors.As(err, &he) || he.Code != code {
			t.Fatalf("%s: err = %v", code, err)
		}
		assertIdentityUntouched(t, kv, cfg)
	}
}

func TestPairRejoinWithoutAKeySendsNothing(t *testing.T) {
	c := newRejoinCloud(t, rejoinAnswer(rejoinTarget, tabletIdentity()))
	kv, cfg := bootRejoin(t, c, false, pairOldStore)
	useApprovalKey(t, "garbage")
	_, err := PairRejoin(context.Background(), cfg, kv, pairCode, rejoinTarget)
	if !errors.Is(err, ErrRejoinNoKey) {
		t.Fatalf("err = %v, want ErrRejoinNoKey", err)
	}
	if n := len(c.sent()); n != 0 {
		t.Fatalf("%d requests reached the cloud without a key", n)
	}
	assertIdentityUntouched(t, kv, cfg)
}

func TestPairRejoinRefusesAReplicaBeforeSending(t *testing.T) {
	c := newRejoinCloud(t, rejoinAnswer(rejoinTarget, tabletIdentity()))
	kv, cfg := bootRejoin(t, c, true, pairOldStore)
	_, err := PairRejoin(context.Background(), cfg, kv, pairCode, rejoinTarget)
	if !errors.Is(err, ErrRejoinReplica) {
		t.Fatalf("err = %v, want ErrRejoinReplica", err)
	}
	if n := len(c.sent()); n != 0 {
		t.Fatalf("%d requests sent by a replica", n)
	}
}

func TestPairRejoinNeverLogsTheCodeOrToken(t *testing.T) {
	// PairRejoin kicks the approval-key report in the background, which logs
	// into the capture while this test reads it: use the locked buffer.
	logged := captureLog(t)
	c := newRejoinCloud(t, rejoinAnswer(rejoinTarget, tabletIdentity()))
	kv, cfg := bootRejoin(t, c, false, pairOldStore)
	if _, err := PairRejoin(context.Background(), cfg, kv, pairCode, rejoinTarget); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), pairCode) || strings.Contains(logged.String(), pairToken) {
		t.Fatalf("log leaks a secret: %s", logged.String())
	}
}

func TestPairFirstTillRejoinHoldsTheCloudsIdAndCommitPersistsIt(t *testing.T) {
	cloud := newFirstTillCloud(t, 200, "")
	kv, cfg := bootFirstBoot(t, cloud.srv.URL)
	useApprovalKey(t, rejoinSeedHex)

	cloud.set(409, rejoinConfirmStep().raw)
	_, err := PairFirstTillRejoin(context.Background(), cfg, pairCode, "Till 1", "", "")
	var rc *RejoinConfirmError
	if !errors.As(err, &rc) {
		t.Fatalf("err = %v, want *RejoinConfirmError", err)
	}
	if _, sent := cloud.sent()["rejoin_device_id"]; sent {
		t.Fatal("unconfirmed request sent rejoin_device_id")
	}

	cloud.set(200, `{"data":{"store_id":"`+pairStore+`","merchant_id":"`+pairMerchant+`","device_id":"`+rejoinTarget+`","device_token":"`+pairToken+`",`+
		`"rejoined":{"device_id":"`+rejoinTarget+`","name":"Tablet","role":"primary","main_till":true},`+
		`"store":{"name":"Cloud Cafe","had_main_till":true}},"error":null}`)
	before := len(kv.writes)
	p, err := PairFirstTillRejoin(context.Background(), cfg, pairCode, "Till 1", "", rc.Till.DeviceID)
	if err != nil {
		t.Fatalf("confirmed: %v", err)
	}
	b := cloud.sent()
	if b["rejoin_device_id"] != rejoinTarget || b["first_till"] != true {
		t.Fatalf("body = %v", b)
	}
	if len(kv.writes) != before {
		t.Fatalf("the held pairing wrote settings: %v", kv.writes[before:])
	}
	if p.DeviceID != rejoinTarget || p.Rejoined == nil || p.Rejoined.Name != "Tablet" || p.Store == nil || !p.Store.HadMainTill {
		t.Fatalf("held = %+v", p)
	}
	if _, err := p.Commit(context.Background(), cfg, kv); err != nil {
		t.Fatal(err)
	}
	if kv.get(keyDeviceID) != rejoinTarget || kv.get(keyTillName) != "Tablet" || kv.get(keyToken) != pairToken {
		t.Fatalf("committed id=%q name=%q", kv.get(keyDeviceID), kv.get(keyTillName))
	}
}

func TestPairFirstTillRejoinRefusesAMismatchedAnswer(t *testing.T) {
	cloud := newFirstTillCloud(t, 200, `{"data":{"store_id":"s","merchant_id":"m","device_id":"till-other","device_token":"`+pairToken+`",`+
		`"rejoined":{"device_id":"till-other","name":"X","role":"primary","main_till":true}},"error":null}`)
	_, cfg := bootFirstBoot(t, cloud.srv.URL)
	useApprovalKey(t, rejoinSeedHex)
	_, err := PairFirstTillRejoin(context.Background(), cfg, pairCode, "Till 1", "", rejoinTarget)
	if err == nil || !errors.Is(err, errPairAnswerRejected) {
		t.Fatalf("err = %v", err)
	}
}

func (c *firstTillCloud) set(status int, reply string) {
	c.mu.Lock()
	c.status, c.reply = status, reply
	c.mu.Unlock()
}
