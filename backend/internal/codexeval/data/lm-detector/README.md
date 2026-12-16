# LM Fingerpoint Detector

This build uses the MIT-licensed bank and calibrated detector from
[Ikaleio/lm-detector at 720dadf3](https://github.com/Ikaleio/lm-detector/tree/720dadf3589b2db2ca4f3646f688915349631bfb).
The bank was built on 2026-12-14 and contains 83 models, including 36 reference
responses for gpt-6.3-astra. The plugin runs the comparison locally and embeds
the upstream license in the management page.

- Keep `shared_detector.bin` and `enrollment-suite.json` from the same upstream
  revision under `data/`. The detector SHA-256 is
  `37c2117e6c96658a23affeb43fffe65504aef3ee50e29fc33c998e99c2e1fda7`.
- Generate `models.json` from upstream, keeping model order and response counts.

  ```sh
  jq '{built_at, models: [.models[] | {id, display_name, family, family_name, response_count}]}' data/unified_bank.json > models.json
  ```

- The parity cases in `../../testdata/lm-detector-golden.json` are the non-strict
  partial-two, truncated, partial-issue-40 and not-model-sorted cases in
  `sdk/conformance/analyze.json`. They retain all reference ranking scores and
  probabilities. The native API omits the decision value for scored runs.

Predictions compare number distributions with this closed set of candidates.
They are estimates and cannot identify an upstream route with certainty.
