import OrchKit

// The harness integration switch (harness.mode), wired the SP-081 way: its
// own AppClient accessor, UnreachableDaemon conformance and FeatureStore
// model.

extension AppClient {
    /// orchd's config and task ledger, as the harness integration UI reads them.
    var harnessIntegration: any HarnessIntegrationAPI {
        switch self {
        case .live(let client): client
        case .unreachable(let standIn): standIn
        }
    }
}

extension UnreachableDaemon: HarnessIntegrationAPI {}

extension AppModel {
    /// The "harness integration is disabled" banner and the disable sheet,
    /// kept current from launch.
    var harness: HarnessIntegrationModel {
        features.get { [client] in HarnessIntegrationModel(api: client.harnessIntegration) }
    }
}
