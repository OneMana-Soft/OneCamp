package helpers

import "context"

// remoteBrainKey marks a run whose brain is an agent run outside the
// workspace (an AG-UI/A2A endpoint): what its tools return is sent there.
type remoteBrainKey struct{}

// WithRemoteBrain marks ctx as a remote brain's run, by the agent's id. Set
// once where a run picks its remote provider; every tool call inherits it.
func WithRemoteBrain(ctx context.Context, agentID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, remoteBrainKey{}, agentID)
}

// RemoteBrain reports the agent whose remote brain this run serves, if any.
// What a tool hands back in such a run leaves the workspace.
func RemoteBrain(ctx context.Context) (agentID string, ok bool) {
	if ctx == nil {
		return "", false
	}
	agentID, ok = ctx.Value(remoteBrainKey{}).(string)
	return agentID, ok
}
