# Rules for agents

| Rule | Check |
| --- | --- |
| `verification` hashes verify sources, not a counter. | `TestVerificationStampMatchesCheckSources` |
| State records keep one value per key. | `TestStateRecordRejectsAmbiguousLines` |
| Probe status is stdout, not CombinedOutput. | `TestEnvProxyProbeStatusIsStdout` |
