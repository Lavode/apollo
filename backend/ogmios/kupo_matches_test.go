package ogmios

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blinklabs-io/gouroboros/ledger/babbage"
	"github.com/blinklabs-io/gouroboros/ledger/common"
)

// fakeUtxo describes a UTxO known to a [fakeKupo]. Its zero value carries
// neither a datum nor a script.
type fakeUtxo struct {
	datum  *fakeDatum
	script *fakeScript
}

// fakeDatum is the datum of a [fakeUtxo].
type fakeDatum struct {
	hash common.Blake2b256
	// "inline" or "hash"
	kind string
	// payload which Kupo will resolve the hash to; nil if it cannot.
	payload []byte
}

// fakeScript is the reference script of a [fakeUtxo].
type fakeScript struct {
	hash     common.Blake2b224
	language string
	// payload which Kupo will resolve the hash to; nil if it cannot.
	payload []byte
}

// matchJSON serializes `u` the way Kup does in a `GET /matches` response.
//
// It uses `testTxHashHex` as transaction ID, and `index` as output index.
//
// Setting `resolveHashes` simulates Kupo having resolved the hashes,
// and will have it populate the `"script"` and `"datum"` fields with the
// relevant fields of [fakeScript] respectively [fakeDatum].
//
// Returns a map of JSON fields to their values.
func (u fakeUtxo) matchJSON(index int, resolveHashes bool) map[string]any {
	match := map[string]any{
		"transaction_id": testTxHashHex,
		"output_index":   index,
		"address":        "addr_test",
		"value":          map[string]any{"ada": map[string]any{"lovelace": 2000000}},
		"datum_hash":     nil,
		"script_hash":    nil,
	}
	if resolveHashes {
		match["datum"] = nil
		match["script"] = nil
	}

	if u.datum != nil {
		match["datum_hash"] = u.datum.hash.String()
		match["datum_type"] = u.datum.kind
		if resolveHashes && u.datum.payload != nil {
			match["datum"] = hex.EncodeToString(u.datum.payload)
		}
	}

	if u.script != nil {
		match["script_hash"] = u.script.hash.String()
		if resolveHashes && u.script.payload != nil {
			match["script"] = map[string]string{
				"language": u.script.language,
				"script":   hex.EncodeToString(u.script.payload),
			}
		}
	}

	return match
}

// cannedResponse is a verbatim HTTP response.
type cannedResponse struct {
	status int
	body   string
}

// matchesRequest is a request made to `GET /matches/{pattern}`.
type matchesRequest struct {
	pattern string
	query   url.Values
}

// fakeKupo serves as a stand-in for Kupo during test.
//
// It lists its UTxOs on /v1/matches and serves /v1/datums/{hash} from a map,
// recording every request.
type fakeKupo struct {
	t *testing.T

	// Which UTxOs to serve on `GET /matches`.
	utxos []fakeUtxo

	// Which datums to serve on `GET /datums/{hash}`, by hex-encoded hash.
	datums map[string][]byte

	// Whether to ignore the `resolve_hashes` flag, to simulate a Kupo before 2.10.
	ignoreResolveHashes bool

	// If set, sent on `GET /matches` instead of the configured list of UTxOs.
	// Meant for simulating errors or malformed responses.
	matchesOverride *cannedResponse

	mu sync.Mutex

	// Requests made to `GET /matches/{pattern}` endpoint.
	matchesRequests []matchesRequest

	// Counter of hits to `GET /datums/{hash}` endpoint.
	datumHits map[string]int
}

// newFakeKupo returns a fake Kupo which knows of the given UTxOs.
func newFakeKupo(t *testing.T, utxos ...fakeUtxo) *fakeKupo {
	t.Helper()
	return &fakeKupo{
		t:         t,
		utxos:     utxos,
		datums:    map[string][]byte{},
		datumHits: map[string]int{},
	}
}

func (f *fakeKupo) serveMatches(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.matchesRequests = append(
		f.matchesRequests,
		matchesRequest{
			pattern: r.PathValue("pattern"),
			query:   r.URL.Query(),
		},
	)

	if f.matchesOverride != nil {
		w.WriteHeader(f.matchesOverride.status)
		_, _ = w.Write([]byte(f.matchesOverride.body))
		return
	}

	resolveHashes := !f.ignoreResolveHashes && r.URL.Query().Has("resolve_hashes")
	matches := make([]map[string]any, 0, len(f.utxos))
	for index, utxo := range f.utxos {
		matches = append(matches, utxo.matchJSON(index, resolveHashes))
	}
	_ = json.NewEncoder(w).Encode(matches)
}

func (f *fakeKupo) serveDatum(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	hash := r.PathValue("hash")
	f.datumHits[hash]++

	// Kupo answers an unknown datum hash with a null datum.
	response := map[string]any{"datum": nil}
	if payload, ok := f.datums[hash]; ok {
		response["datum"] = hex.EncodeToString(payload)
	}
	_ = json.NewEncoder(w).Encode(response)
}

func (f *fakeKupo) totalDatumHits() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	total := 0
	for _, n := range f.datumHits {
		total += n
	}

	return total
}

// start begins serving f and returns the server's endpoint.
func (f *fakeKupo) start() string {
	f.t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/matches/{pattern}", f.serveMatches)
	mux.HandleFunc("GET /v1/datums/{hash}", f.serveDatum)

	server := httptest.NewServer(mux)
	f.t.Cleanup(server.Close)

	return server.URL
}

// queryKupoUtxos queries the Kupo at `endpoint` for UTxOs at `testAddress(t)`.
//
// Meant to be used with a stubbed Kupo from [newFakeKupo].
func queryKupoUtxos(t *testing.T, endpoint string) ([]common.Utxo, error) {
	t.Helper()

	chain := testChainContext(t, Config{
		OgmiosEndpoint: testOgmiosEndpoint,
		KupoEndpoint:   endpoint,
		KupoTimeout:    5 * time.Second,
	})

	return chain.UtxosContext(t.Context(), testAddress(t))
}

func outputOf(t *testing.T, utxo common.Utxo) *babbage.BabbageTransactionOutput {
	t.Helper()

	output, ok := utxo.Output.(*babbage.BabbageTransactionOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", utxo.Output)
	}
	return output
}

var (
	testDatumCbor = []byte{0x18, 0x2a} // CBOR integer 42
	testDatumHash = common.Blake2b256Hash(testDatumCbor)

	// An inline datum Kupo resolves, and one it does not.
	resolvedInlineDatum   = &fakeDatum{hash: testDatumHash, kind: "inline", payload: testDatumCbor}
	unresolvedInlineDatum = &fakeDatum{hash: testDatumHash, kind: "inline"}
)

// Test that a Kupo which provided resolved datums is not queried for them a
// second time.
func TestKupoUtxosUseResolvedInlineDatums(t *testing.T) {
	// One UTxO with a datum, one with no datum.
	kupo := newFakeKupo(t,
		fakeUtxo{datum: resolvedInlineDatum},
		fakeUtxo{},
	)

	utxos, err := queryKupoUtxos(t, kupo.start())
	if err != nil {
		t.Fatal(err)
	}
	if len(utxos) != 2 {
		t.Fatalf("utxo count = %d, want 2", len(utxos))
	}

	if got := outputOf(t, utxos[0]).Datum(); got == nil || !bytes.Equal(got.Cbor(), testDatumCbor) {
		t.Fatalf("inline datum = %v, want CBOR %x", got, testDatumCbor)
	}

	// .DatumOption is set if the UTxO has either an inline datum, or a datum hash.
	// This differs from the .Datum() method which returns, if present, an inline datum.
	if outputOf(t, utxos[1]).DatumOption != nil {
		t.Fatal("output without a datum must have no datum option")
	}

	if hits := kupo.totalDatumHits(); hits != 0 {
		t.Fatalf("/v1/datums requests = %d, want 0", hits)
	}
}

// Test that Kupo is asked for unspent outputs at requested address.
func TestKupoUtxosQueryUnspentAtAddress(t *testing.T) {
	kupo := newFakeKupo(t)
	if _, err := queryKupoUtxos(t, kupo.start()); err != nil {
		t.Fatal(err)
	}

	if len(kupo.matchesRequests) != 1 {
		t.Fatalf("matches requests = %d, want 1", len(kupo.matchesRequests))
	}
	request := kupo.matchesRequests[0]

	expectedPattern := testAddress(t).String()
	if request.pattern != expectedPattern {
		t.Fatalf("pattern = %q, want %q", request.pattern, expectedPattern)
	}

	if !request.query.Has("unspent") {
		t.Fatalf("query = %v, want unspent outputs only", request.query)
	}
}

// Test that fallback queries (e.g. for pre-v2.10.0) work.
func TestKupoUtxosFallback(t *testing.T) {
	// Two UTxOs with a datum
	kupo := newFakeKupo(t,
		fakeUtxo{datum: resolvedInlineDatum},
		fakeUtxo{datum: resolvedInlineDatum},
	)

	// Have Kupo ignore requests to resolve hashes, but tell it what to respond
	// to `GET /datums/{hash}`.
	kupo.ignoreResolveHashes = true
	kupo.datums[testDatumHash.String()] = testDatumCbor

	utxos, err := queryKupoUtxos(t, kupo.start())
	if err != nil {
		t.Fatal(err)
	}

	if len(utxos) != 2 {
		t.Fatalf("utxos = %d, want 2", len(utxos))
	}

	for i, utxo := range utxos {
		if got := outputOf(t, utxo).Datum(); got == nil || !bytes.Equal(got.Cbor(), testDatumCbor) {
			t.Fatalf("utxo %d inline datum = %v, want CBOR %x", i, got, testDatumCbor)
		}
	}

	if hits := kupo.datumHits[testDatumHash.String()]; hits != 1 {
		t.Fatalf("/v1/datums requests for shared hash = %d, want 1", hits)
	}
}

func TestKupoUtxosRejectUnknownInlineDatum(t *testing.T) {
	// Single UTxO where Kupo doesn't know the datum.
	kupo := newFakeKupo(t, fakeUtxo{datum: unresolvedInlineDatum})

	if _, err := queryKupoUtxos(t, kupo.start()); err == nil {
		t.Fatal("expected an error for an inline datum Kupo cannot resolve")
	}
}

// Test that a mismatch between resolved datum and its hash returns an error,
// rather than trying to re-fetch the datum from Kupo.
func TestKupoUtxosRejectMismatchedResolvedDatum(t *testing.T) {
	kupo := newFakeKupo(t,
		fakeUtxo{
			datum: &fakeDatum{
				hash:    testDatumHash, // Hash is valid for 0x18 0x2a
				kind:    "inline",
				payload: []byte{0x18, 0x2b},
			},
		},
	)

	_, err := queryKupoUtxos(t, kupo.start())
	if err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("err = %v, want an inline datum hash mismatch", err)
	}

	if hits := kupo.totalDatumHits(); hits != 0 {
		t.Fatalf("/v1/datums requests = %d, want 0", hits)
	}
}

// Test that while Kupo may resolve hash (non-inline) datums, the returned
// value, representing an on-chain output carries only the hash.
func TestKupoUtxosKeepHashDatumAsHash(t *testing.T) {
	kupo := newFakeKupo(t,
		fakeUtxo{
			datum: &fakeDatum{
				hash:    testDatumHash,
				kind:    "hash",
				payload: testDatumCbor,
			},
		},
	)

	utxos, err := queryKupoUtxos(t, kupo.start())
	if err != nil {
		t.Fatal(err)
	}

	output := outputOf(t, utxos[0])
	if output.Datum() != nil {
		t.Fatal("hash datum must not become an inline datum")
	}
	if got := output.DatumHash(); got == nil || *got != testDatumHash {
		t.Fatalf("datum hash = %v, want %s", got, testDatumHash)
	}
}

func TestKupoUtxosPopulateResolvedScripts(t *testing.T) {
	script := common.PlutusV2Script{0x01, 0x02, 0x03}
	kupo := newFakeKupo(t,
		fakeUtxo{
			script: &fakeScript{
				hash:     script.Hash(),
				language: "plutus:v2",
				payload:  script,
			},
		},
		// No script.
		fakeUtxo{},
		// A script Kupo does not know.
		fakeUtxo{
			script: &fakeScript{
				hash: script.Hash(),
			},
		},
	)

	utxos, err := queryKupoUtxos(t, kupo.start())
	if err != nil {
		t.Fatal(err)
	}

	if len(utxos) != 3 {
		t.Fatalf("utxos = %d, want 3", len(utxos))
	}

	refScript := outputOf(t, utxos[0]).TxOutScriptRef
	if refScript == nil {
		t.Fatal("resolved script did not populate the script reference")
	}

	got, ok := refScript.Script.(common.PlutusV2Script)
	if !ok || !bytes.Equal(got, script) {
		t.Fatalf("script = %T %x, want PlutusV2 %x", refScript.Script, got, script)
	}

	for i, utxo := range utxos[1:] {
		if outputOf(t, utxo).TxOutScriptRef != nil {
			t.Fatalf("utxo %d has a script reference", i+1)
		}
	}
}

// Test that unresolved scripts (if no flag present, or pre-`v2.10.0`) don't
// end up in the output.
func TestKupoUtxosOmitUnresolvedScripts(t *testing.T) {
	script := common.PlutusV2Script{0x01, 0x02, 0x03}
	kupo := newFakeKupo(t,
		fakeUtxo{
			script: &fakeScript{
				hash:     script.Hash(),
				language: "plutus:v2",
				payload:  script,
			},
		},
	)
	kupo.ignoreResolveHashes = true

	utxos, err := queryKupoUtxos(t, kupo.start())
	if err != nil {
		t.Fatal(err)
	}

	if len(utxos) != 1 {
		t.Fatalf("utxos = %d, want 1", len(utxos))
	}

	if outputOf(t, utxos[0]).TxOutScriptRef != nil {
		t.Fatal("unresolved script must not populate the script reference")
	}
}

func TestKupoUtxosRejectMismatchedResolvedScript(t *testing.T) {
	kupo := newFakeKupo(t,
		// UTxO with a script whose payload doesn't match the hash.
		fakeUtxo{
			script: &fakeScript{
				hash:     common.Blake2b224{0xab},
				language: "plutus:v2",
				payload:  []byte{0x01, 0x02, 0x03},
			},
		},
	)

	_, err := queryKupoUtxos(t, kupo.start())
	if err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("err = %v, want a script hash mismatch", err)
	}
}

func TestKupoUtxosRejectEmptyScriptPayload(t *testing.T) {
	for _, language := range []string{"native", "plutus:v2"} {
		t.Run(language, func(t *testing.T) {
			kupo := newFakeKupo(t, fakeUtxo{
				script: &fakeScript{
					hash:     common.Blake2b224{0xab},
					language: language,
					payload:  []byte{},
				},
			},
			)

			_, err := queryKupoUtxos(t, kupo.start())
			if err == nil || !strings.Contains(err.Error(), "failed to parse script ref") {
				t.Fatalf("err = %v, want a script ref error", err)
			}
		})
	}
}

func TestKupoUtxosRejectUnknownScriptLanguage(t *testing.T) {
	kupo := newFakeKupo(t, fakeUtxo{script: &fakeScript{
		hash:     common.Blake2b224{0xab},
		language: "plutus:v9",
		payload:  []byte{0x01, 0x02, 0x03},
	}})

	_, err := queryKupoUtxos(t, kupo.start())
	if err == nil || !strings.Contains(err.Error(), "plutus:v9") {
		t.Fatalf("err = %v, want an unknown script language error", err)
	}
}

func TestKupoUtxosRejectErrorStatus(t *testing.T) {
	kupo := newFakeKupo(t)
	kupo.matchesOverride = &cannedResponse{
		status: http.StatusBadRequest,
		body:   `{"hint": "Invalid query operator!"}`,
	}

	_, err := queryKupoUtxos(t, kupo.start())
	if err == nil || !strings.Contains(err.Error(), "Invalid query operator") {
		t.Fatalf("err = %v, want an error carrying Kupo's hint", err)
	}
}

func TestKupoUtxosRejectMalformedBody(t *testing.T) {
	for name, body := range map[string]string{
		"truncated":               `[{"transaction_id": `,
		"object rather than list": `{"transaction_id": "aa"}`,
		"missing fields":          `[{"datum": 42}]`,
	} {
		t.Run(name, func(t *testing.T) {
			kupo := newFakeKupo(t)
			kupo.matchesOverride = &cannedResponse{
				status: http.StatusOK,
				body:   body,
			}

			_, err := queryKupoUtxos(t, kupo.start())
			if err == nil || !strings.Contains(err.Error(), "unable to parse body") {
				t.Fatalf("err = %v, want a decode error", err)
			}
		})
	}
}
