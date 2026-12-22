# Ogmios and Kupo

Apollo owns the constructor types. You do not pass `*ogmigo.Client` or
`*kugo.Client` into the public API, so the client library major version is not
frozen for the life of 2.x.

```go
import "github.com/Salvionied/apollo/v2/backend/ogmios"

ctx, err := ogmios.NewOgmiosChainContext(ogmios.Config{
    OgmiosEndpoint: "ws://localhost:1337",
    KupoEndpoint:   "http://localhost:1442",
    NetworkId:      1,
})
if err != nil {
    return err
}
```

`OgmiosEndpoint` is required. HTTP(S) URLs are accepted and dialed as `ws` /
`wss`. `KupoEndpoint` is optional: without Kupo, the context still answers
queries Ogmios serves, but it reports neither `CapabilityUtxos` nor
`CapabilityScriptCbor`. `UtxoByRef` is served by Ogmios itself.

`KupoTimeout` bounds each Kupo HTTP request; zero leaves the client default.

Protocol and genesis parameters are cached for five minutes per context, so
the repeated reads made while building a transaction do not each become an
Ogmios query. Reuse one context across transactions to benefit from it.

## Kupo resolves inline datum and reference scripts

If running against Kupo from version `v2.10.0` onward, address UTxO queries
(`ctx.Utxos(...)`) will have Kupo try and resolve inline datum script hashes in
the initial response. In this case, returned outputs will have their `.Datum()`
populated. For older versions, Apollo will fetch datums by issuing one
additional query per UTxO. Inline datums are checked against their hashes, and
an error is returned if this check fails.

'Hash' datums (i.e. non-inline datums, where only the hash is stored on-chain)
will not have their datum resolved - even if it is known to Kupo - so that
outputs with such can be distinguished from those with inline datums.

Similarly, such versions of Kupo will resolve reference-script hashes, with
returned outputs having their `.RefScript()` populated. For older versions,
unlike with inline datums, Apollo will not resolve scripts on its own. As with
inline datums, resolved reference scripts are checked against their hashes, and
an error is returned if this check fails, or if the script specifies an unknown
language.

## Connection reuse

Queries reuse Ogmios WebSocket connections instead of dialing one per query.
Each connection carries one query at a time; concurrent queries dial extra
connections, and up to `OgmiosMaxIdleConns` (default 4) stay open between
queries. An idle connection is closed after `OgmiosIdleTimeout` (default 30
seconds); keep it below the idle timeout of any proxy in front of Ogmios. A
negative `OgmiosMaxIdleConns` dials a new connection for every query, as
earlier releases did.

Call `CloseIdleConnections` when you are done with a context to close its idle
connections right away:

```go
defer ctx.CloseIdleConnections()
```

A query on a reused connection that the server has closed is retried once on a
new connection. Transaction submission is never retried, so a submission that
fails on a broken connection returns the error rather than risking a duplicate
submission.

## Custom transports

`NewOgmiosChainContextFromClients(ogmiosClient, kupoClient, networkId)` is the
escape hatch for tests and custom transports. Both client interfaces are
Apollo's (`ogmios.OgmiosClient`, `ogmios.KupoClient`). `ogmiosClient` is
required; `kupoClient` may be nil.

## Protocol-parameter decoding

Ogmios v6.1.0 and later encode lovelace-valued parameters as
`{"ada": {"lovelace": N}}`. Apollo accepts that shape and the older
`{"lovelace": N}` shape. An unrecognized shape or missing required key is an
error — previously every lovelace field decoded as zero, which zeroed
`minFeeConstant` and underpriced every transaction by 155381 lovelace on
mainnet. Shelley genesis decoding is similarly strict (`activeSlotsCoefficient`
as a ratio string, `slotLength` as a positive whole number of seconds,
`startTime`, `maxReferenceScriptsSize`).
