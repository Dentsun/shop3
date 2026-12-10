package web

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/db"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/ids"
	"github.com/Dentsun/shop3/internal/orders"
)

const (
	// pageCaller is the idempotency caller of every page POST; the page holds no API key (ADR 0037).
	pageCaller = "page"
	// maxFormBytes caps a page POST's body: page routes do not pass through the API's body limit.
	maxFormBytes = 8 << 10
	// quoteLife is how long the token the browser asks for may live: under the acquirer's five-minute maximum,
	// and set on the shop's clock, never the browser's (ADR 0038).
	quoteLife = 4 * time.Minute
)

// notices are the plain sentences the Bag page shows, by the code an outcome stores.
var notices = map[string]string{ //nolint:gosec // plain sentences keyed by outcome code, not credentials
	"declined":    "Your card was declined. Your bag is still here; try another card.",
	"refused":     "The card could not be used for this bag. Your bag is still here; try again.",
	"not_ready":   "Your bag changed or timed out. Check it and pay again.",
	"unavailable": "The card service did not answer. Try again in a moment.",
	"busy":        "The shop is busy. Try again in a moment.",
	"paid_twice":  "This payment was already sent. Reload the bag to see the result.",
	"sent_twice":  "That change was already sent. Reload the bag and try again.",
	"cant_add":    "That item can't be added to the bag.",
	"no_token":    "The card step did not finish. Enter the card and pay again.",
	"expired":     "Your bag was cleared after 15 minutes without a change.",
}

// outcome is what a page POST stores as its 200 reply, so a repeated key replays it (the idempotency store keeps
// 2xx replies only, so a 303 is never stored itself). To is where the browser goes next; Page is a page-session ID
// the request minted, so a replay sets the same cookie; Notice is a code of notices; Message is an input error's own
// sentence, in a 400 that is never stored.
type outcome struct {
	To      string            `json:"to,omitempty"`
	Page    string            `json:"page,omitempty"`
	Notice  string            `json:"notice,omitempty"`
	Message string            `json:"message,omitempty"`
	typed   *checkout.Address // the address form's values to show again; never stored
}

func outcomeReply(status int, o outcome) (idempotency.Reply, error) {
	body, err := json.Marshal(o)
	return idempotency.Reply{Status: status, Body: body}, err
}

// bagPage is the Bag screen: the open session's lines and total, and what the card script needs to tokenize.
type bagPage struct {
	Lines        []bagLine
	Total        string
	Ready        bool // ready_for_payment: the card form shows
	SessionID    string
	Merchant     string
	Currency     string // upper case, as the acquirer takes it
	AmountMinor  int64
	AcquirerBase string
	Notices      []string
	PayKey       string
	Ship         checkout.Address // the address form's values: the saved address, or what was typed
	ShipKey      string
	Bag          int
}

type bagLine struct {
	ProductID, Name, Image, Price string
	Quantity                      int
	RemoveKey                     string
}

// newBagPage shows s, an open session or the zero Session for an empty bag. Each line shows the picture copied into
// it when it was added (P5).
func newBagPage(s checkout.Session, acquirerBase string) bagPage {
	b := bagPage{
		Total: usd(s.TotalMinor), Ready: s.Status == checkout.ReadyForPayment, SessionID: s.ID, Merchant: s.MerchantID,
		Currency: strings.ToUpper(s.Currency), AmountMinor: s.TotalMinor, AcquirerBase: acquirerBase, PayKey: formKey(), ShipKey: formKey(),
	}
	if s.ShipTo != nil {
		b.Ship = *s.ShipTo
	}
	for _, it := range s.Items {
		b.Lines = append(b.Lines, bagLine{
			ProductID: it.ProductID, Name: it.Name, Image: it.Image, Price: usd(it.UnitAmount), Quantity: it.Quantity, RemoveKey: formKey(),
		})
	}
	b.Bag = itemCount(s)
	for _, m := range s.Messages {
		if m.Code != "missing" { // an empty bag says so itself
			b.Notices = append(b.Notices, sentence(m.Content)+".")
		}
	}
	return b
}

func itemCount(s checkout.Session) int {
	n := 0
	for _, it := range s.Items {
		n += it.Quantity
	}
	return n
}

// formKey is a new idempotency key for one rendered form. crypto/rand cannot fail since Go 1.24, so neither can this.
func formKey() string {
	k, _ := ids.New("pk_")
	return k
}

// quote is GET /bag/quote: the bounds the browser puts on the token it asks the acquirer for.
type quote struct {
	MerchantID        string `json:"merchant_id"`
	CheckoutSessionID string `json:"checkout_session_id"`
	AmountMinor       int64  `json:"amount_minor"`
	Currency          string `json:"currency"`
	ExpiresAt         string `json:"expires_at"`
}

func newQuote(s checkout.Session, now time.Time) quote {
	return quote{
		MerchantID: s.MerchantID, CheckoutSessionID: s.ID, AmountMinor: s.TotalMinor, Currency: strings.ToUpper(s.Currency),
		ExpiresAt: now.Add(quoteLife).UTC().Truncate(time.Second).Format(time.RFC3339),
	}
}

// currentBag reads the open checkout session of a page session. A session that is completed, canceled or gone is
// an empty bag; expired says it lapsed without a change.
func (d Deps) currentBag(ctx context.Context, q db.DBTX, pageID string) (s checkout.Session, expired bool, err error) {
	csID, err := db.New(q).GetPageSessionCheckout(ctx, pageID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && csID == nil) {
		return checkout.Session{}, false, nil
	}
	if err != nil {
		return checkout.Session{}, false, err
	}
	s, err = d.Sessions.Get(ctx, q, *csID)
	switch {
	case errors.Is(err, checkout.ErrNotFound):
		return checkout.Session{}, false, nil
	case err != nil:
		return checkout.Session{}, false, err
	case open(s):
		return s, false, nil
	}
	return checkout.Session{}, s.Status == checkout.Canceled && !d.Clock.Now().Before(s.ExpiresAt), nil
}

func open(s checkout.Session) bool {
	return s.Status == checkout.NotReadyForPayment || s.Status == checkout.ReadyForPayment
}

// bagCount is how many items the request's bag holds, for the top bar. No valid cookie is 0 and no query.
func (d Deps) bagCount(r *http.Request) (int, error) {
	id, ok := d.pageID(r)
	if !ok {
		return 0, nil
	}
	s, _, err := d.currentBag(r.Context(), d.DB, id)
	return itemCount(s), err
}

func (d Deps) bag(w http.ResponseWriter, r *http.Request) {
	d.renderBag(w, r, http.StatusOK, outcome{})
}

// renderBag reads the bag afresh and shows it with the outcome's sentence. Every response that shows the bag gets
// the policy that lets the card script reach the acquirer.
func (d Deps) renderBag(w http.ResponseWriter, r *http.Request, status int, o outcome) {
	var s checkout.Session
	var expired bool
	if id, ok := d.pageID(r); ok {
		var err error
		if s, expired, err = d.currentBag(r.Context(), d.DB, id); err != nil {
			d.failCode(w, r, "bag_read")
			return
		}
	}
	b := newBagPage(s, d.AcquirerBase)
	var lead []string
	for _, m := range []string{o.Message, notices[o.Notice]} {
		if m != "" {
			lead = append(lead, m)
		}
	}
	if expired {
		lead = append(lead, notices["expired"])
	}
	b.Notices = append(lead, b.Notices...)
	if o.typed != nil {
		b.Ship = *o.typed
	}
	w.Header().Set("Content-Security-Policy", d.bagPolicy())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = bagView(b).Render(r.Context(), w) // a failed write means the browser left
}

// bagPolicy is pagePolicy with the acquirer's origin added to connect-src, in network-sim mode only: the mock is on
// the shop's own origin.
func (d Deps) bagPolicy() string {
	u, err := url.Parse(d.AcquirerBase)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return pagePolicy
	}
	return strings.Replace(pagePolicy, "connect-src 'self'", "connect-src 'self' "+u.Scheme+"://"+u.Host, 1)
}

func (d Deps) bagQuote(w http.ResponseWriter, r *http.Request) {
	var s checkout.Session
	if id, ok := d.pageID(r); ok {
		var err error
		if s, _, err = d.currentBag(r.Context(), d.DB, id); err != nil {
			d.failCode(w, r, "quote_read")
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if s.Status != checkout.ReadyForPayment {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"not_ready"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(newQuote(s, d.Clock.Now()))
}

// readForm caps and parses a page POST. Any field outside allowed and key, a repeated field or a key that is not
// valid text is a 400 that echoes nothing back: a card field can never reach the shop's handlers (P3).
func readForm(w http.ResponseWriter, r *http.Request, allowed ...string) (url.Values, string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	err := r.ParseForm()
	for name, vs := range r.PostForm {
		if len(vs) != 1 || (name != "key" && !slices.Contains(allowed, name)) {
			err = errors.New("unexpected field")
		}
	}
	key := r.PostForm.Get("key")
	if err != nil || !idempotency.ValidKey(key) {
		http.Error(w, "The shop could not read that request. Reload the page and try again.", http.StatusBadRequest)
		return nil, "", false
	}
	return r.PostForm, key, true
}

// bagFingerprint makes a key reused by another page session, or for another product, a conflict, not a replay.
func bagFingerprint(pageID, productID string) []byte {
	sum := sha256.Sum256([]byte(pageID + "\x00" + productID))
	return sum[:]
}

// claimBag creates or locks the page session's row, then locks its checkout session. Two changes to one bag
// therefore run one after the other. open is false when the bag has no open session.
func (d Deps) claimBag(ctx context.Context, tx pgx.Tx, pageID string) (s checkout.Session, isOpen bool, err error) {
	csID, err := db.New(tx).ClaimPageSession(ctx, db.ClaimPageSessionParams{ID: pageID, Now: d.Clock.Now()})
	if err != nil || csID == nil {
		return checkout.Session{}, false, err
	}
	s, err = d.Sessions.Lock(ctx, tx, *csID)
	if errors.Is(err, checkout.ErrNotFound) {
		return checkout.Session{}, false, nil
	}
	return s, err == nil && open(s), err
}

// inputs are the session's lines as a request to Update, with change applied to them.
func inputs(items []checkout.Item, change func([]checkout.ItemInput) []checkout.ItemInput) []checkout.ItemInput {
	in := make([]checkout.ItemInput, len(items))
	for i, it := range items {
		in[i] = checkout.ItemInput{ProductID: it.ProductID, Quantity: it.Quantity}
	}
	return change(in)
}

// bagAdd is POST /bag: one more of product_id. The first add of a visitor with no valid cookie makes the page
// session, inside the claim's transaction, and the stored outcome carries its ID.
func (d Deps) bagAdd(w http.ResponseWriter, r *http.Request) {
	form, key, ok := readForm(w, r, "product_id")
	if !ok {
		return
	}
	productID := form.Get("product_id")
	pageID, _ := d.pageID(r)
	var minted string
	if pageID == "" {
		var err error
		if minted, err = ids.New("ps_"); err != nil {
			d.failCode(w, r, "bag_add")
			return
		}
	}
	ctx := r.Context()
	reply, _, err := d.Keys.Run(ctx, pageCaller, "POST /bag", key, bagFingerprint(pageID, productID), func(tx pgx.Tx) (idempotency.Reply, error) {
		cur, isOpen, err := d.claimBag(ctx, tx, cmp.Or(pageID, minted))
		if err != nil {
			return idempotency.Reply{}, err
		}
		if !catalog.ValidID(productID) {
			return outcomeReply(http.StatusBadRequest, outcome{Notice: "cant_add"})
		}
		p, err := catalog.GetIn(ctx, tx, productID)
		if errors.Is(err, catalog.ErrNotFound) || (err == nil && p.Kind != catalog.KindGoods) {
			return outcomeReply(http.StatusBadRequest, outcome{Notice: "cant_add"})
		}
		if err != nil {
			return idempotency.Reply{}, err
		}
		if isOpen {
			_, err = d.Sessions.Update(ctx, tx, cur.ID, inputs(cur.Items, func(in []checkout.ItemInput) []checkout.ItemInput {
				if i := slices.IndexFunc(in, func(it checkout.ItemInput) bool { return it.ProductID == productID }); i >= 0 {
					in[i].Quantity++
					return in
				}
				return append(in, checkout.ItemInput{ProductID: productID, Quantity: 1})
			}))
		} else {
			var s checkout.Session
			if s, err = d.Sessions.Create(ctx, tx, []checkout.ItemInput{{ProductID: productID, Quantity: 1}}); err == nil {
				err = db.New(tx).SetPageSessionCheckout(ctx, db.SetPageSessionCheckoutParams{CheckoutSessionID: &s.ID, Now: d.Clock.Now(), ID: cmp.Or(pageID, minted)})
			}
		}
		// Too many of one item, or too many lines: a 400 with the session's own sentence, never stored.
		var input *checkout.InputError
		if errors.As(err, &input) {
			return outcomeReply(http.StatusBadRequest, outcome{Message: sentence(input.Message) + "."})
		}
		if err != nil {
			return idempotency.Reply{}, err
		}
		return outcomeReply(http.StatusOK, outcome{To: "/bag", Page: minted})
	})
	d.answer(w, r, "bag_add", "sent_twice", reply, err)
}

// bagRemove is POST /bag/remove: drops product_id's line. Lines are removed by product, not by line ID, because
// line IDs are positions that shift after a removal. With no page session there is nothing to remove.
func (d Deps) bagRemove(w http.ResponseWriter, r *http.Request) {
	form, key, ok := readForm(w, r, "product_id")
	if !ok {
		return
	}
	pageID, ok := d.pageID(r)
	if !ok {
		http.Redirect(w, r, "/bag", http.StatusSeeOther)
		return
	}
	productID := form.Get("product_id")
	ctx := r.Context()
	reply, _, err := d.Keys.Run(ctx, pageCaller, "POST /bag/remove", key, bagFingerprint(pageID, productID), func(tx pgx.Tx) (idempotency.Reply, error) {
		cur, isOpen, err := d.claimBag(ctx, tx, pageID)
		if err != nil {
			return idempotency.Reply{}, err
		}
		in := inputs(cur.Items, func(in []checkout.ItemInput) []checkout.ItemInput {
			return slices.DeleteFunc(in, func(it checkout.ItemInput) bool { return it.ProductID == productID })
		})
		if isOpen && len(in) != len(cur.Items) {
			if _, err := d.Sessions.Update(ctx, tx, cur.ID, in); err != nil {
				return idempotency.Reply{}, err
			}
		}
		return outcomeReply(http.StatusOK, outcome{To: "/bag"})
	})
	d.answer(w, r, "bag_remove", "sent_twice", reply, err)
}

// bagAddress is POST /bag/address: where the bag's goods go. A field the shop cannot take shows the bag again with a
// 400, the field's sentence and the typed values, and stores nothing. With no open bag there is nothing to address.
func (d Deps) bagAddress(w http.ResponseWriter, r *http.Request) {
	form, key, ok := readForm(w, r, "name", "line_one", "line_two", "city", "state", "postal_code", "country")
	if !ok {
		return
	}
	typed := checkout.Address{Name: form.Get("name"), LineOne: form.Get("line_one"), LineTwo: form.Get("line_two"), City: form.Get("city"),
		State: form.Get("state"), PostalCode: form.Get("postal_code"), Country: form.Get("country")}
	addr, err := typed.Clean()
	if err != nil {
		var input *checkout.InputError
		if !errors.As(err, &input) {
			d.failCode(w, r, "bag_address")
			return
		}
		d.renderBag(w, r, http.StatusBadRequest, outcome{Message: sentence(input.Message) + ".", typed: &typed})
		return
	}
	pageID, ok := d.pageID(r)
	if !ok {
		http.Redirect(w, r, "/bag", http.StatusSeeOther)
		return
	}
	ctx := r.Context()
	fields, _ := json.Marshal(addr) // a struct of strings cannot fail to encode
	reply, _, err := d.Keys.Run(ctx, pageCaller, "POST /bag/address", key, bagFingerprint(pageID, string(fields)), func(tx pgx.Tx) (idempotency.Reply, error) {
		cur, isOpen, err := d.claimBag(ctx, tx, pageID)
		if err != nil {
			return idempotency.Reply{}, err
		}
		if isOpen {
			if _, err := d.Sessions.SetShipTo(ctx, tx, cur.ID, nil, &addr); err != nil {
				return idempotency.Reply{}, err
			}
		}
		return outcomeReply(http.StatusOK, outcome{To: "/bag"})
	})
	d.answer(w, r, "bag_address", "sent_twice", reply, err)
}

// bagPay is POST /bag/pay: the shared payment step (orders.Service.Pay) with the token the card script got. An
// approval goes to the order; a decline or a refused token shows the bag again, still open, for a new token (P1).
// A busy shop (orders.ErrBusy) shows it with a 503 and stores nothing, so the same key can pay again.
func (d Deps) bagPay(w http.ResponseWriter, r *http.Request) {
	form, key, ok := readForm(w, r, "token")
	if !ok {
		return
	}
	token := form.Get("token")
	if !orders.ValidToken(token) {
		d.renderBag(w, r, http.StatusBadRequest, outcome{Notice: "no_token"})
		return
	}
	pageID, ok := d.pageID(r)
	if !ok {
		d.renderBag(w, r, http.StatusConflict, outcome{Notice: "not_ready"})
		return
	}
	csID, err := db.New(d.DB).GetPageSessionCheckout(r.Context(), pageID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && csID == nil) {
		d.renderBag(w, r, http.StatusConflict, outcome{Notice: "not_ready"})
		return
	}
	if err != nil {
		d.failCode(w, r, "bag_pay")
		return
	}
	reply, _, err := d.Payments.Pay(r.Context(), d.Keys, pageCaller, "POST /bag/pay", key,
		orders.CompleteInput{SessionID: *csID, Token: token}, payReply)
	if errors.Is(err, orders.ErrBusy) {
		slog.WarnContext(r.Context(), "bag pay answered busy", "error", err)
		w.Header().Set("Retry-After", "1")
		d.renderBag(w, r, http.StatusServiceUnavailable, outcome{Notice: "busy"})
		return
	}
	d.answer(w, r, "bag_pay", "paid_twice", reply, err)
}

// payReply turns a payment's outcome into the outcome stored: approved, declined and refused are 200s; a session
// that is not ready and an acquirer that did not answer are not stored, so the same key can run again.
func payReply(res orders.Result, err error) (idempotency.Reply, error) {
	switch {
	case errors.Is(err, checkout.ErrNotFound):
		return outcomeReply(http.StatusConflict, outcome{Notice: "not_ready"})
	case err != nil:
		return idempotency.Reply{}, err
	}
	switch res.Outcome {
	case orders.Approved:
		return outcomeReply(http.StatusOK, outcome{To: "/orders/" + res.Order.ID})
	case orders.Declined, orders.Refused:
		return outcomeReply(http.StatusOK, outcome{Notice: string(res.Outcome)})
	case orders.Unavailable:
		return outcomeReply(http.StatusServiceUnavailable, outcome{Notice: "unavailable"})
	}
	return outcomeReply(http.StatusConflict, outcome{Notice: "not_ready"})
}

// answer turns a page POST's reply, stored or replayed, into a 303 or the bag shown again. conflict is the notice
// for a key reused with another request.
func (d Deps) answer(w http.ResponseWriter, r *http.Request, code, conflict string, reply idempotency.Reply, err error) {
	if errors.Is(err, idempotency.ErrConflict) {
		d.renderBag(w, r, http.StatusUnprocessableEntity, outcome{Notice: conflict})
		return
	}
	var o outcome
	if err == nil {
		err = json.Unmarshal(reply.Body, &o)
	}
	if err != nil {
		d.failCode(w, r, code)
		return
	}
	if reply.Status == http.StatusOK && o.To != "" {
		if o.Page != "" {
			http.SetCookie(w, d.pageCookie(o.Page))
		}
		http.Redirect(w, r, o.To, http.StatusSeeOther)
		return
	}
	d.renderBag(w, r, reply.Status, o)
}

// failCode answers 500 and logs only a fixed code: a page error never logs a form value, the cookie, a key or a
// token (ADR 0037).
func (Deps) failCode(w http.ResponseWriter, r *http.Request, code string) {
	slog.ErrorContext(r.Context(), "page request failed", "code", code)
	http.Error(w, "Something went wrong. Try again in a moment.", http.StatusInternalServerError)
}
