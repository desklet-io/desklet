package runtimes

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/hoststate"
)

const OfferRetry = time.Hour

// OfferFullAccess names only the model lists of unprotected runs on a protected computer; nothing pays with it
const OfferFullAccess Payment = "full-access"

type Choice struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

type Model struct {
	Value   string   `json:"value"`
	Name    string   `json:"name"`
	Efforts []Choice `json:"efforts"`
}

type Offer struct {
	Fingerprint    string    `json:"fingerprint"`
	Models         []Model   `json:"models"`
	DefaultEfforts []Choice  `json:"defaultEfforts"`
	DefaultModel   string    `json:"defaultModel,omitempty"`
	Failed         bool      `json:"failed,omitempty"`
	At             time.Time `json:"at"`
}

func (d Detected) Fingerprint(way Payment, hostVersion, protection string) string {
	fp := strings.Join([]string{d.Version, hostVersion, strconv.FormatBool(d.SignedIn), string(d.Key), protection,
		d.Prefs.Model, d.Prefs.Effort}, "|")
	if way != PaymentChatGPT || d.ChatGPT == nil {
		return fp
	}

	tier, account := d.ChatGPT.Identity()
	sum := sha256.Sum256([]byte(account))
	return strings.Join([]string{fp, string(way), tier, hex.EncodeToString(sum[:8])}, "|")
}

// the key way keeps the program's own offer files and run ids
func OfferID(id string, way Payment) string {
	if own := offerWay(way); own != "" {
		return id + "-" + own
	}
	return id
}

func offerWay(way Payment) string {
	if way == PaymentChatGPT || way == OfferFullAccess {
		return string(way)
	}
	return ""
}

func (o Offer) Due(fingerprint string, now time.Time) bool {
	if o.Fingerprint != fingerprint {
		return true
	}
	return o.Failed && !now.Before(o.At.Add(OfferRetry))
}

func LoadOffer(dir *hoststate.Dir, id string, way Payment) (Offer, error) {
	var o Offer
	err := dir.LoadOffer(id, offerWay(way), &o)
	return o, err
}

func SaveOffer(dir *hoststate.Dir, id string, way Payment, o Offer) error {
	return dir.SaveOffer(id, offerWay(way), o)
}
