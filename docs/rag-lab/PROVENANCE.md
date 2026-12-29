# Source provenance and publication scope

This repository is a modified distribution of Tencent/WeKnora. The reconstruction workspace identified upstream commit `6027c0d176134947f491960577309f0809d231c6` as its initial source baseline; subsequent local application and parser improvements are included in this initial source snapshot. It is not a transfer of the upstream Git history.

Original Tencent copyright notices, MIT terms and third-party notices remain in LICENSE and THIRD_PARTY_NOTICES.md. The module name is intentionally retained for internal import compatibility.

Included: current Go backend, Python DocReader, Vue frontend, source configuration, migrations, relevant unit tests, and bundled documentation needed for compilation.

Excluded: local credentials, runtime databases, binaries, model weights, downloaded research originals, interrupted download files, captured model requests/responses, private local experiment archives, installed dependencies and generated deployment output. Opt-in workspace replay drivers are not a public benchmark and require separately supplied data.

Upstream credential-redaction tests contain deliberately fake key-shaped strings and private-key header fragments. These were compared to the unchanged upstream fixtures during export and are retained to preserve test behavior; no actual deployment credential is included.

This publication does not imply production acceptance. The optional query-bias switch remains off by default; automatic LLM source planning and LLM proposition chunking are not enabled.
