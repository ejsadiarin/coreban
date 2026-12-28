package push_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/push"
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// owner is one caller driving the API with a fixed injected identity.
type owner struct {
	t  *testing.T
	h  http.Handler
	id uuid.UUID
}

func newOwner(t *testing.T) owner {
	id := uuid.New()
	return owner{t: t, id: id, h: testharness.Router(t, testharness.Identity{
		Owner: id, Scopes: []string{"coreban:read", "coreban:write"}, Timezone: "UTC",
	})}
}

func (o owner) do(method, path string, body any) *httptest.ResponseRecorder {
	o.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			o.t.Fatalf("encode body: %v", err)
		}
	}
	rec := httptest.NewRecorder()
	o.h.ServeHTTP(rec, httptest.NewRequest(method, path, &buf))
	return rec
}

func expect(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body)
	}
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

// device is a browser's side of a push subscription: the keys it would
// decrypt pushes with.
type device struct {
	endpoint string
	priv     *ecdh.PrivateKey
	auth     []byte
}

func newDevice(t *testing.T) device {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return device{endpoint: "https://fcm.googleapis.com/fcm/send/" + uuid.NewString(), priv: priv, auth: auth}
}

// subscription is the device as PushSubscription.toJSON() sends it.
func (d device) subscription() map[string]any {
	b64 := base64.RawURLEncoding.EncodeToString
	return map[string]any{
		"endpoint": d.endpoint,
		"keys":     map[string]string{"p256dh": b64(d.priv.PublicKey().Bytes()), "auth": b64(d.auth)},
	}
}

// decrypt opens an aes128gcm push body (RFC 8188, keyed per RFC 8291) as
// the browser would.
func (d device) decrypt(t *testing.T, body []byte) []byte {
	t.Helper()
	salt, idLen := body[:16], int(body[20])
	serverPub, err := ecdh.P256().NewPublicKey(body[21 : 21+idLen])
	if err != nil {
		t.Fatalf("server key: %v", err)
	}
	shared, err := d.priv.ECDH(serverPub)
	if err != nil {
		t.Fatal(err)
	}
	info := append(append([]byte("WebPush: info\x00"), d.priv.PublicKey().Bytes()...), serverPub.Bytes()...)
	ikm, _ := hkdf.Key(sha256.New, shared, d.auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idLen:], nil)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	plain = bytes.TrimRight(plain, "\x00")
	if len(plain) == 0 || plain[len(plain)-1] != 2 {
		t.Fatalf("no record delimiter")
	}
	return plain[:len(plain)-1]
}

// pushService is a fake of every browser's push service: it records each
// push by endpoint and answers with the status set for that endpoint (201
// by default).
type pushService struct {
	mu     sync.Mutex
	got    map[string][]*http.Request
	bodies map[string][][]byte
	status map[string]int
}

func newPushService() *pushService {
	return &pushService{got: map[string][]*http.Request{}, bodies: map[string][][]byte{}, status: map[string]int{}}
}

func (p *pushService) Do(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	url := r.URL.String()
	p.got[url] = append(p.got[url], r)
	p.bodies[url] = append(p.bodies[url], body)
	status := http.StatusCreated
	if s, ok := p.status[url]; ok {
		status = s
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader(""))}, nil
}

func (p *pushService) answer(endpoint string, status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status[endpoint] = status
}

func (p *pushService) pushes(endpoint string) ([]*http.Request, [][]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.got[endpoint], p.bodies[endpoint]
}

type settings struct {
	NtfyTopic   *string `json:"ntfy_topic"`
	PushDevices int     `json:"push_devices"`
}

func (o owner) settings() settings {
	o.t.Helper()
	rec := o.do(http.MethodGet, "/api/coreban/settings", nil)
	expect(o.t, rec, http.StatusOK)
	return decode[settings](o.t, rec)
}

func (o owner) subscribe(d device) {
	o.t.Helper()
	expect(o.t, o.do(http.MethodPut, "/api/coreban/push/devices", d.subscription()), http.StatusNoContent)
}

type item struct {
	ID           string  `json:"id"`
	NextFireAt   *string `json:"next_fire_at"`
	Paused       *string `json:"paused"`
	LastDelivery *struct {
		Error *string `json:"error"`
	} `json:"last_delivery"`
}

func (o owner) remind(body map[string]any) item {
	o.t.Helper()
	rec := o.do(http.MethodPost, "/api/coreban/reminders", body)
	expect(o.t, rec, http.StatusCreated)
	return decode[item](o.t, rec)
}

func (o owner) reminder(id string) item {
	o.t.Helper()
	rec := o.do(http.MethodGet, "/api/coreban/reminders/"+id, nil)
	expect(o.t, rec, http.StatusOK)
	return decode[item](o.t, rec)
}

func once(at time.Time) map[string]any {
	return map[string]any{"kind": "once", "at": at.UTC().Format("2006-01-02T15:04")}
}

// tick runs one dispatch through Web Push alone, with the clock at now.
func tick(t *testing.T, svc *pushService, now time.Time) error {
	t.Helper()
	sender := &push.Sender{Store: &push.Store{Pool: testharness.Postgres(t)}, Client: svc}
	d := reminder.NewDispatcher(testharness.Postgres(t), reminder.Targets{{Name: "web push", Notifier: sender}}, func() time.Time { return now })
	return d.Tick(context.Background())
}

func TestTheKeyIsMadeOnceAndKept(t *testing.T) {
	o := newOwner(t)
	rec := o.do(http.MethodGet, "/api/coreban/push", nil)
	expect(t, rec, http.StatusOK)
	first := decode[map[string]string](t, rec)["public_key"]
	if raw, err := base64.RawURLEncoding.DecodeString(first); err != nil || len(raw) != 65 || raw[0] != 4 {
		t.Fatalf("public_key = %q, want an uncompressed P-256 point, base64url", first)
	}
	// A fresh server (a restart) serves the same key.
	again := decode[map[string]string](t, newOwner(t).do(http.MethodGet, "/api/coreban/push", nil))["public_key"]
	if again != first {
		t.Errorf("key after restart = %q, want %q", again, first)
	}
}

func TestADeviceIsATargetUntilItIsRemoved(t *testing.T) {
	o := newOwner(t)
	if got := o.settings(); got.PushDevices != 0 {
		t.Fatalf("new owner push_devices = %d", got.PushDevices)
	}
	d := newDevice(t)
	o.subscribe(d)
	o.subscribe(d) // the browser renewed it: still one device
	if got := o.settings(); got.PushDevices != 1 {
		t.Fatalf("push_devices = %d after subscribing, want 1", got.PushDevices)
	}
	r := o.remind(map[string]any{"message": "water the plants", "schedule": once(time.Now().Add(2 * time.Hour))})
	if r.Paused != nil {
		t.Errorf("a reminder of an owner with only a device is paused: %s", *r.Paused)
	}

	// Someone else can't remove it.
	stranger := newOwner(t)
	expect(t, stranger.do(http.MethodDelete, "/api/coreban/push/devices?endpoint="+d.endpoint, nil), http.StatusNoContent)
	if got := o.settings(); got.PushDevices != 1 {
		t.Fatalf("a stranger removed the device")
	}

	expect(t, o.do(http.MethodDelete, "/api/coreban/push/devices?endpoint="+d.endpoint, nil), http.StatusNoContent)
	if got := o.settings(); got.PushDevices != 0 {
		t.Errorf("push_devices = %d after removing, want 0", got.PushDevices)
	}
	if r := o.reminder(r.ID); r.Paused == nil || *r.Paused != reminder.PausedNoTarget {
		t.Errorf("with no target left, paused = %v, want %s", r.Paused, reminder.PausedNoTarget)
	}
}

func TestABrowserSubscribedByAnotherAccountMovesToIt(t *testing.T) {
	a, b, d := newOwner(t), newOwner(t), newDevice(t)
	a.subscribe(d)
	b.subscribe(d)
	if a.settings().PushDevices != 0 || b.settings().PushDevices != 1 {
		t.Errorf("devices = a %d, b %d; want the browser to be b's only", a.settings().PushDevices, b.settings().PushDevices)
	}
}

func TestOnlyBrowserPushServicesAreAccepted(t *testing.T) {
	o := newOwner(t)
	d := newDevice(t)
	for _, endpoint := range []string{
		"http://fcm.googleapis.com/fcm/send/x",       // not https
		"https://10.0.0.5/push",                      // an internal host
		"https://coreban:8080/api/coreban/boards",    // the homelab
		"https://googleapis.com.evil.example/x",      // a lookalike
		"https://user:pw@fcm.googleapis.com/x",       // credentials
		"https://fcm.googleapis.com:8443/fcm/send/x", // a port
	} {
		sub := d.subscription()
		sub["endpoint"] = endpoint
		expect(t, o.do(http.MethodPut, "/api/coreban/push/devices", sub), http.StatusBadRequest)
	}
	sub := d.subscription()
	sub["keys"] = map[string]string{"p256dh": "", "auth": "x"}
	expect(t, o.do(http.MethodPut, "/api/coreban/push/devices", sub), http.StatusBadRequest)
	for _, endpoint := range []string{
		"https://updates.push.services.mozilla.com/wpush/v2/x",
		"https://web.push.apple.com/QGx",
		"https://wns2-par02p.notify.windows.com/w/?token=x",
	} {
		sub := newDevice(t).subscription()
		sub["endpoint"] = endpoint
		expect(t, o.do(http.MethodPut, "/api/coreban/push/devices", sub), http.StatusNoContent)
	}
}

func TestAReminderReachesEachDeviceOnceAsACoreNotification(t *testing.T) {
	o := newOwner(t)
	phone, laptop := newDevice(t), newDevice(t)
	o.subscribe(phone)
	o.subscribe(laptop)
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Minute)
	r := o.remind(map[string]any{"message": "renew the cert", "schedule": once(at)})
	svc := newPushService()

	if err := tick(t, svc, at); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if err := tick(t, svc, at.Add(time.Minute)); err != nil {
		t.Fatalf("second tick: %v", err)
	}
	for name, d := range map[string]device{"phone": phone, "laptop": laptop} {
		reqs, bodies := svc.pushes(d.endpoint)
		if len(reqs) != 1 {
			t.Fatalf("%s got %d pushes, want 1", name, len(reqs))
		}
		var p push.Payload
		if err := json.Unmarshal(d.decrypt(t, bodies[0]), &p); err != nil {
			t.Fatalf("%s payload: %v", name, err)
		}
		want := push.Payload{
			Title: "Reminder", Body: "renew the cert", Tag: "reminder-" + r.ID,
			URL: "/dashboard/kanban/reminders", Reminder: r.ID,
			Level: "emergency", // until the owner picks another
			Owner: o.id.String(), Message: "renew the cert",
		}
		if p != want {
			t.Errorf("%s payload = %+v, want %+v", name, p, want)
		}
		h := reqs[0].Header
		if !strings.HasPrefix(h.Get("Authorization"), "vapid t=") || h.Get("TTL") == "0" || h.Get("Urgency") != "high" {
			t.Errorf("%s headers = %v, want VAPID auth, a TTL, high urgency", name, h)
		}
	}
	if d := o.reminder(r.ID).LastDelivery; d == nil || d.Error != nil {
		t.Errorf("last_delivery = %+v, want sent", d)
	}
}

func TestADeviceThePushServiceForgotIsForgotten(t *testing.T) {
	o := newOwner(t)
	d := newDevice(t)
	o.subscribe(d)
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Minute)
	r := o.remind(map[string]any{"message": "gone", "schedule": once(at)})
	svc := newPushService()
	svc.answer(d.endpoint, http.StatusGone)

	if err := tick(t, svc, at); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if got := o.settings().PushDevices; got != 0 {
		t.Errorf("push_devices = %d, want the gone device forgotten", got)
	}
	if d := o.reminder(r.ID).LastDelivery; d == nil || d.Error == nil {
		t.Errorf("last_delivery = %+v, want the failure recorded", d)
	}
}

func TestAPushServiceThatIsDownGetsTheReminderOnceItIsBack(t *testing.T) {
	o := newOwner(t)
	d := newDevice(t)
	o.subscribe(d)
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Minute)
	r := o.remind(map[string]any{"message": "later", "schedule": once(at)})
	svc := newPushService()
	svc.answer(d.endpoint, http.StatusServiceUnavailable)

	if err := tick(t, svc, at); !errors.Is(err, reminder.ErrRetryLater) {
		t.Fatalf("tick while down = %v, want ErrRetryLater", err)
	}
	if got := o.reminder(r.ID); got.NextFireAt == nil || got.LastDelivery == nil || got.LastDelivery.Error == nil {
		t.Fatalf("after the push service was down: %+v, want it put back, saying why", got)
	}
	svc.answer(d.endpoint, http.StatusCreated)
	if err := tick(t, svc, at.Add(time.Minute)); err != nil {
		t.Fatalf("tick once back: %v", err)
	}
	if reqs, _ := svc.pushes(d.endpoint); len(reqs) != 2 {
		t.Errorf("pushes = %d, want the failed one and one more", len(reqs))
	}
}

func TestOneDeviceDownDoesNotResendToTheOthers(t *testing.T) {
	o := newOwner(t)
	up, down := newDevice(t), newDevice(t)
	o.subscribe(up)
	o.subscribe(down)
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Minute)
	o.remind(map[string]any{"message": "once", "schedule": once(at)})
	svc := newPushService()
	svc.answer(down.endpoint, http.StatusServiceUnavailable)

	for i := range 3 {
		if err := tick(t, svc, at.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
	}
	if reqs, _ := svc.pushes(up.endpoint); len(reqs) != 1 {
		t.Errorf("the device that was up got %d pushes, want 1", len(reqs))
	}
}

func TestALateReminderSnoozesItsOwnMessage(t *testing.T) {
	o := newOwner(t)
	d := newDevice(t)
	o.subscribe(d)
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Minute)
	o.remind(map[string]any{"message": "stretch", "schedule": once(at)})
	svc := newPushService()

	if err := tick(t, svc, at.Add(time.Hour)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	_, bodies := svc.pushes(d.endpoint)
	if len(bodies) != 1 {
		t.Fatalf("pushes = %d, want 1", len(bodies))
	}
	var p push.Payload
	_ = json.Unmarshal(d.decrypt(t, bodies[0]), &p)
	if !p.Late || p.Title != "Late reminder" || !strings.HasPrefix(p.Body, "stretch\n\nIt was set for") || p.Message != "stretch" {
		t.Errorf("payload = %+v, want a late body but the bare message to snooze", p)
	}
}

func TestAReminderOnACardOpensTheCard(t *testing.T) {
	o := newOwner(t)
	d := newDevice(t)
	o.subscribe(d)
	board := decode[struct {
		ID      string `json:"id"`
		Columns []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"columns"`
	}](t, o.do(http.MethodPost, "/api/coreban/boards", map[string]any{"name": "Home"}))
	rec := o.do(http.MethodPost, "/api/coreban/boards/"+board.ID+"/cards", map[string]any{"title": "Fix the gate", "column_id": board.Columns[0].ID})
	expect(t, rec, http.StatusCreated)
	card := decode[struct {
		ID string `json:"id"`
	}](t, rec).ID
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Minute)
	o.remind(map[string]any{"message": "gate", "schedule": once(at), "card_id": card})
	svc := newPushService()

	if err := tick(t, svc, at); err != nil {
		t.Fatalf("tick: %v", err)
	}
	_, bodies := svc.pushes(d.endpoint)
	if len(bodies) != 1 {
		t.Fatalf("pushes = %d, want 1", len(bodies))
	}
	var p push.Payload
	_ = json.Unmarshal(d.decrypt(t, bodies[0]), &p)
	if p.Card != card || p.Board != board.ID || p.URL != "/dashboard/kanban/"+board.ID+"?card="+card {
		t.Errorf("payload = %+v, want the card and its board's page", p)
	}
	done := ""
	for _, c := range board.Columns {
		if c.Status == "done" {
			done = c.ID
			break
		}
	}
	if done == "" || p.DoneColumn != done {
		t.Errorf("done_column_id = %q, want the board's first Done column %q", p.DoneColumn, done)
	}
	if p.Message != "gate" || p.Owner != o.id.String() {
		t.Errorf("payload message/owner = %q/%q, want what Snooze repeats and whose it is", p.Message, p.Owner)
	}
}
