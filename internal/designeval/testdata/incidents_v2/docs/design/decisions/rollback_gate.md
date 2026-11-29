# Decision: Canary Rollback Confirmation Gate (`rollback_gate`)

In @flow:auto_triage_and_rollback, @service:commander requires explicit responder confirmation via @method:commander.confirm_mitigation before calling @client:commander.deploy_controller, preventing transient upstream 5xx bursts from triggering unreviewed production rollbacks.
