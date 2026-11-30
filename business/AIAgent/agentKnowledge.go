package business

// Per-agent knowledge sources: a curated set of channels/docs/projects the
// agent is always grounded on. At run time we pull text from each source AS THE
// OWNER (permissions re-checked by the same reads the assistant uses;
// inaccessible sources are silently skipped), bounded in size, and prepend it to
// the agent's system prompt. Additive: an agent with no sources is unchanged.
//
// The grounding is read for the run, so a run someone other than the owner
// asked for reads it within their reach too: a source they could not open
// themselves is skipped like any other inaccessible one, rather than being put
// in front of a model that answers them.
//
// A remote brain (AG-UI or A2A, run outside the workspace) is sent the
// grounding, so a doc goes to it only as its label lets the doc's content be
// shared outside the workspace (labelBusiness.MayLeaveEach, ExternalShare): one it
// refuses is left out and named in the run's steps, never sent and never
// dropped unsaid. The workspace's own provider is grounded on it as before.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	aiBusiness "github.com/akashc777/OneCamp/business/AI"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/AIAgent"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
)

const (
	knowledgePerSourceMaxChars = 1500
	knowledgeTotalMaxChars     = 6000
	knowledgeChannelMaxMsgs    = 20
)

// buildKnowledgeContext returns the grounding block for an agent's knowledge
// sources, or "" when there are none or nothing is readable, and the docs a
// remote brain isn't sent (leftOut), each a skipped read_doc. Bounded in total
// size so it can't blow the context budget (which also re-bounds downstream).
func buildKnowledgeContext(ctx context.Context, agent *model.AiAgent) (kc string, leftOut []toolCallRecord) {
	raw := strings.TrimSpace(agent.Knowledge)
	if raw == "" || raw == "[]" {
		return "", nil
	}
	var refs []KnowledgeRef
	if err := json.Unmarshal([]byte(raw), &refs); err != nil || len(refs) == 0 {
		return "", nil
	}
	ownerInfo, err := aiBusiness.BuildUserInfoByUserUUID(ctx, agent.CreatedBy.String())
	if err != nil || ownerInfo == nil {
		return "", nil
	}

	gate := newRequesterGate(ctx)
	refused := remoteBrainRefusals(ctx, gate, ownerInfo, agent, refs)
	var b strings.Builder
	total := 0
	for _, ref := range refs {
		label := strings.TrimSpace(ref.Label)
		if label == "" {
			label = ref.Type
		}
		if why := refused[ref.Id]; ref.Type == "doc" && why != "" {
			leftOut = append(leftOut, toolCallRecord{Tool: "read_doc", Params: map[string]string{"doc_uuid": ref.Id, "source": label},
				Skipped: why, Governance: govBlocked})
			continue
		}
		text := strings.TrimSpace(fetchKnowledge(ctx, gate, ownerInfo, ref))
		if text == "" {
			continue
		}
		if len(text) > knowledgePerSourceMaxChars {
			text = text[:knowledgePerSourceMaxChars] + "…"
		}
		block := "## " + label + "\n" + text + "\n\n"
		if total+len(block) > knowledgeTotalMaxChars {
			break
		}
		b.WriteString(block)
		total += len(block)
	}
	if b.Len() == 0 {
		return "", leftOut
	}
	return "\n\nReference knowledge you are grounded on (read-only context):\n" + b.String(), leftOut
}

// remoteBrainRefusals is why each doc of refs isn't sent to agent's remote
// brain, by doc id: its label's refusal (labelBusiness.MayLeaveEach,
// ExternalShare, every doc's label read in one read), or that the labels
// couldn't be read. None for a brain the workspace runs, or for a doc the
// run's asker couldn't read (skipped unsaid, as any source they can't open).
func remoteBrainRefusals(ctx context.Context, gate *requesterGate, ownerInfo *userModels.UserInfo, agent *model.AiAgent, refs []KnowledgeRef) map[string]string {
	if !agent.Remote() {
		return nil
	}
	reads := make([]ai.ProposedAction, 0, len(refs))
	for _, ref := range refs {
		if ref.Type == "doc" {
			reads = append(reads, ai.ProposedAction{ToolName: "read_doc", Params: map[string]string{"doc_uuid": ref.Id}})
		}
	}
	unread := gate.refusals(ctx, reads, map[string]bool{"read_doc": true})
	var docs []string
	for _, read := range reads {
		if unread[ai.ActionSignature(read)] == "" {
			docs = append(docs, read.Params["doc_uuid"])
		}
	}
	if len(docs) == 0 {
		return nil
	}
	who := labelBusiness.WhoOf(ctx, ownerInfo.UserDgraphInfo.Uid, ownerInfo.UserDgraphInfo.Uuid, false, agent.Id.String())
	each, err := labelBusiness.MayLeaveEach(ctx, who, "doc", docs, labelBusiness.ExternalShare)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AIAgent: the knowledge docs' labels for a remote brain: %+v", err)
		each = map[string]error{}
		for _, doc := range docs {
			each[doc] = err
		}
	}
	why := map[string]string{}
	for doc, err := range each {
		var refused *helpers.Refusal
		if errors.As(err, &refused) {
			why[doc] = refused.Msg
			continue
		}
		why[doc] = "This doc's label couldn't be read, so it wasn't sent to the remote agent."
	}
	return why
}

// fetchKnowledge reads one source AS THE OWNER, reusing the existing
// permission-checked read paths/executors. Unknown/inaccessible -> "". A channel
// is read through the semantic index, which narrows to the run's asker itself.
func fetchKnowledge(ctx context.Context, gate *requesterGate, ownerInfo *userModels.UserInfo, ref KnowledgeRef) string {
	switch ref.Type {
	case "channel":
		return aiBusiness.GetRecentChannelTranscript(ctx, ownerInfo, ref.Id, knowledgeChannelMaxMsgs)
	case "doc":
		return runReadExecutor(ctx, gate, ownerInfo, "read_doc", map[string]string{"doc_uuid": ref.Id})
	case "project":
		return runReadExecutor(ctx, gate, ownerInfo, "read_project", map[string]string{"project_uuid": ref.Id})
	}
	return ""
}

// runReadExecutor invokes a read-only tool executor as the owner (permissions
// re-checked inside the executor) and returns its text, or "" on any error or
// when the run's asker could not read it themselves.
func runReadExecutor(ctx context.Context, gate *requesterGate, ownerInfo *userModels.UserInfo, tool string, params map[string]string) string {
	action := ai.ProposedAction{ToolName: tool, Params: params}
	if gate.refusal(ctx, action) != "" {
		return ""
	}
	exec, ok := ai.GetExecutor(tool)
	if !ok {
		return ""
	}
	res, _, err := exec(ctx, action, ownerInfo.UserDgraphInfo.Uuid)
	if err != nil {
		return ""
	}
	return res
}
