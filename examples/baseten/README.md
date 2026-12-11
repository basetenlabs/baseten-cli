# Baseten Model APIs: publish each served model's facts in its models listing

- Upstream surface: Baseten Model APIs https://docs.baseten.co/inference/model-apis/overview
  (OpenAI- and Anthropic-SDK-compatible inference; `baseten model-api list`
  enumerates served models).
- Deliverables: `client/check.ts` (reference client, bun/node) and `server/`
  (a listing item whose `describedby` carries a model-layer facts document in
  the published shape, contract H4; fixture limits are illustrative).
- Integration point (host side): the model listing a client already reads —
  one descriptor per item from the serving deployment's own facts (H1-H5),
  so clients learn the window the deployment actually serves; client
  precedence is C4.
- Verification: `bun client/check.ts server/listing.json llama-3.3-70b` prints
  `{"model":"llama-3.3-70b","layer":"model","context":131072,"output":8192}` with
  digest and size verified.
