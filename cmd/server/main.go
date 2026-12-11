package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	taskBusiness "github.com/akashc777/OneCamp/business/Task"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	importBusiness "github.com/akashc777/OneCamp/business/Import"
	importProvider "github.com/akashc777/OneCamp/business/Import/provider"

	"os/signal"
	"syscall"

	"github.com/akashc777/OneCamp/business"
	aiBusiness "github.com/akashc777/OneCamp/business/AI"
	agentBusiness "github.com/akashc777/OneCamp/business/AIAgent"
	aicoworker "github.com/akashc777/OneCamp/business/AICoworker"
	mcpBusiness "github.com/akashc777/OneCamp/business/AIMCP"
	approvalsBusiness "github.com/akashc777/OneCamp/business/Approvals"
	archiveBusiness "github.com/akashc777/OneCamp/business/Archive"
	assigneeRepairBusiness "github.com/akashc777/OneCamp/business/AssigneeRepair"
	attachmentBusiness "github.com/akashc777/OneCamp/business/Attachment"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	chatBusiness "github.com/akashc777/OneCamp/business/Chat"
	chatThreadBusiness "github.com/akashc777/OneCamp/business/ChatThread"
	checkInBusiness "github.com/akashc777/OneCamp/business/CheckIn"
	commandBusiness "github.com/akashc777/OneCamp/business/Command"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	githubBusiness "github.com/akashc777/OneCamp/business/GitHub"
	importReviewBusiness "github.com/akashc777/OneCamp/business/ImportReview"
	liveKitBusiness "github.com/akashc777/OneCamp/business/LiveKit"
	mcpServerBusiness "github.com/akashc777/OneCamp/business/MCPServer"
	marketplaceBusiness "github.com/akashc777/OneCamp/business/Marketplace"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	recordingBusiness "github.com/akashc777/OneCamp/business/Recording"
	schedulerBusiness "github.com/akashc777/OneCamp/business/Scheduler"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	slackBridgeBusiness "github.com/akashc777/OneCamp/business/SlackBridge"
	sweepBusiness "github.com/akashc777/OneCamp/business/Sweep"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	chatNotificationBusiness "github.com/akashc777/OneCamp/business/UserChatNotification"
	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	workflowBusiness "github.com/akashc777/OneCamp/business/Workflow"
	authController "github.com/akashc777/OneCamp/controllers/Auth"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/avscan"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/env"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	"github.com/akashc777/OneCamp/initializers/loggerInit"
	"github.com/akashc777/OneCamp/initializers/minioInit"
	"github.com/akashc777/OneCamp/initializers/mqttInit"
	"github.com/akashc777/OneCamp/initializers/oauth"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/otelInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	aiModels "github.com/akashc777/OneCamp/models/postgres/AI"
	importModels "github.com/akashc777/OneCamp/models/postgres/Import"
	linkSecretModel "github.com/akashc777/OneCamp/models/postgres/LinkSecret"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
	emailService "github.com/akashc777/OneCamp/services/Email"
	saml "github.com/akashc777/OneCamp/services/SAML"
	"github.com/joho/godotenv"

	// A conversation's call writes its post when it starts (calls CALLS-3b): its sink registers itself.
	_ "github.com/akashc777/OneCamp/business/Huddle"
	journey "github.com/akashc777/OneCamp/services/Journey"

	customMiddleware "github.com/akashc777/OneCamp/middleware"
	"github.com/akashc777/OneCamp/router"
)

// runsAsClientSubcommand reports whether this process was started as a
// subcommand that talks to a REMOTE instance rather than being the server.
//
// One predicate, used by both init and main, so the two cannot drift into
// disagreeing about what this process is: an init that prepares a server while
// main runs a client is the kind of split that only shows up in production.
func runsAsClientSubcommand() bool {
	_, kind := helpers.SubcommandOf(os.Args)
	return kind == helpers.ClientSubcommand
}

func init() {
	// A client subcommand needs none of this process's server configuration, so
	// a missing .env must not kill it. The fatal is right for the server -- a
	// developer who has not copied .sample.env gets a clear message instead of
	// "connection refused" fifty lines later -- and wrong for a check that is
	// meant to run from a laptop or a CI job against a deployed instance.
	if runsAsClientSubcommand() {
		env.LoadEnvVariablesOptional()
		return
	}

	// load .env
	env.LoadEnvVariables()

}

type Config struct {
	Port string
}

type Application struct {
	Config Config
	// Role is which half of the server this process is; see helpers.ServiceRole.
	Role helpers.ServiceRole
}

// Serve starts the HTTP server and blocks until the provided context is cancelled.
// On cancellation it performs a graceful shutdown with a 30s timeout.
func (app *Application) Serve(ctx context.Context) error {

	port := os.Getenv("PORT")
	role := app.Role

	// A worker serves only /health, on the same port, so the same compose
	// healthcheck and the same orchestrator probe work for either role. It
	// mounts none of the API: a worker that answered requests would be an api
	// replica that also happened to be running the loops, which is "all" by
	// another name and not what the operator asked for.
	handler := router.Routes()
	if !role.ServesHTTP() {
		handler = healthOnlyHandler()
	}

	srv := &http.Server{
		Addr:    fmt.Sprintf(":%s", port),
		Handler: handler,
		// Production timeouts. Defaults (none) leave the server
		// vulnerable to slowloris-style attacks. We pick generous
		// values so multi-GB Slack-import uploads still succeed:
		//
		//   ReadHeaderTimeout — header must arrive in 10s; trivially
		//                       short because headers are small.
		//   ReadTimeout       — 6h envelope for the whole request body.
		//                       Slack imports stream multi-GB ZIPs and
		//                       a transcontinental upload at modest
		//                       bandwidth can take an hour or two.
		//   WriteTimeout      — 6h envelope for the response body.
		//                       Long-poll endpoints, streaming
		//                       downloads, and large multipart
		//                       responses live within this.
		//   IdleTimeout       — keep-alives drop after 2m of inactivity
		//                       so connection-pool churn stays bounded.
		//   MaxHeaderBytes    — 1 MB caps malicious headers (default
		//                       is 1 MB but we set explicitly so the
		//                       value is reviewable in one place).
		//
		// Per-route stricter timeouts are applied via the individual
		// handlers' use of context deadlines.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       6 * time.Hour,
		WriteTimeout:      6 * time.Hour,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 20,
	}

	// Start server in a goroutine so the main goroutine can wait for the signal
	helpers.GoSafeLoop("http.server", func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			helpers.LogErrorWithContext(ctx, "Server error: %v", err)
		}
	})

	helpers.MessageLogs.InfoLog.Printf("Server started on port %s", port)

	// Which OPTIONAL subsystems this binary was built with. Logged because it is the
	// first question when a feature is missing from the UI, and the answer differs by
	// EDITION rather than by configuration: OneCamp v1 is built without the AI packages,
	// so nothing registers "ai" and the frontend correctly offers no AI. Without this
	// line an operator comparing two installs has no way to tell an AI-free build from
	// one whose AI is merely switched off.
	//
	// Names, not statuses. A subsystem may still be initialising at this point, so
	// "compiled in" is the fact that is true and stable here.
	helpers.MessageLogs.InfoLog.Printf("Optional subsystems in this build: %v",
		helpers.RegisteredFeatures())

	// Block until the signal context is cancelled (Ctrl+C / SIGTERM)
	<-ctx.Done()

	helpers.MessageLogs.InfoLog.Println("Shutting down server gracefully...")

	// Give active requests 30 seconds to finish
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("server shutdown failed: %w", err)
	}

	helpers.MessageLogs.InfoLog.Println("Server stopped")
	return nil

}

// startBackgroundLoops starts every loop that takes work from the store or the
// bus and drives it to completion: the queues, the sweeps, the engines. This is
// the half of the process a SERVICE_ROLE=worker replica is, and the half a
// SERVICE_ROLE=api replica does without.
//
// EVERY LOOP GOES HERE, NOT IN Serve. A loop started from Serve directly would
// run on an api replica too, which is the one place it must not; the guard test
// in cmd/server holds the line. Order within the function is the order the
// calls had when they were started inline, kept because two of them depend on
// it (the retention sweep before the evidence receipts, for the reason at the
// call).
func startBackgroundLoops(ctx context.Context) {
	// Start Background Auto-Archiver
	archiveBusiness.StartAutoArchiver(ctx)
	// Once: when each older task entered its status, for "time in status".
	taskBusiness.StartStatusSinceBackfill(ctx)
	// Once per install: every private doc's privacy and sharing onto its AI
	// search entries, which saves had been rewriting as public.
	docBusiness.EmbeddingAccessBackfill.Start(ctx)
	// Once per install: every task's assignee now onto its AI search entry,
	// which a hand-over made before they were written left naming the old one
	// (the AI edition's; nothing without it).
	taskBusiness.StartAIAssigneeBackfill(ctx)
	// Once per install: every doc's global search entries rewritten from the
	// doc (who may find it, whether it is deleted), and its comments' too.
	docBusiness.SearchRepair.Start(ctx)
	// Once per install: who each doc's body mentions moves from Postgres
	// (resource_mentions, resource_mention_syncs) to the doc's Mention node in
	// the graph, the one mention store (store audit D1).
	docBusiness.MentionMove.Start(ctx)
	// Once per install: the task comments an import brought before imports
	// wrote a person's comment's entry, findable by the task's readers, but
	// those of imports before their provider's fix, which stay out of search.
	importBusiness.CommentSearchRepair.Start(ctx)
	// Once per install: an event's docs, boards and tasks moved from
	// calendar_event_files onto its CalEvent node as links (store audit D3).
	calendarBusiness.EventFilesMove.Start(ctx)
	// Once per install: a group's messages left in search under an id it had
	// before someone was added, moved to the id it has now.
	chatBusiness.GroupingRepair.Start(ctx)
	// Once per install: the files of posts, messages and comments deleted
	// before a delete took them off with the item.
	attachmentBusiness.DeletedFilesRepair.Start(ctx)
	// Once per install: each person's stray graph nodes (one per file an
	// import kept for them) merged into their own node, backed up first; a
	// dry run that only says what it would do unless PERSON_NODE_MERGE=run.
	userBusiness.StartStrayMerge(ctx)
	// Once per install: who old Todoist and Notion imports added, for admins to review.
	importReviewBusiness.StartScan(ctx)
	// Once per install, at once: a review of what each import from before its
	// provider's fix let every project member read, before the admins' notice
	// looks for them. Then, every start, those reviews re-checked against the
	// source in the background until none is left (business/Import recheck.go).
	if _, _, err := importBusiness.RecheckCandidates.Run(ctx); err != nil {
		helpers.MessageLogs.ErrorLog.Printf("Old imports' access reviews (the re-check tries again): %v", err)
	}
	importBusiness.StartRechecks(ctx)
	// Once per install, once that re-check has gone through every old import:
	// the admins' notice of what it did (business/ImportReview accessNotice.go).
	importReviewBusiness.AccessNotice.Start(ctx)
	// Once per install: each file an import kept for a task, linked to the
	// task, which older imports never managed, so their tasks didn't list it.
	importBusiness.TaskFileRepair.Start(ctx)
	// Once per install: old assignments brought into line with the rule a
	// task is assigned by, each assignee it would refuse now taken off, and
	// each project's admins told who and how many (business/AssigneeRepair).
	assigneeRepairBusiness.Repair.Start(ctx)
	// Once per install: each old task comment, owned by its writer until
	// 6 Nov 2026 and so listed for nobody, re-owned to whom it is addressed
	// (its task's assignee, else its maker), batched a page a write after a
	// logged dry-run count; resumable (business/Task commentOwnerRepair.go).
	taskBusiness.CommentOwnerRepair.Start(ctx)
	// Every start: an @handle for each member who has none (accounts from
	// before handles), derived from their name.
	userBusiness.StartHandleBackfill(ctx)
	// Every start: a search name for each person who has none (people saved
	// before there were search names), so people searches find them.
	userBusiness.StartSearchNameBackfill(ctx)
	// Once per install: each call from before calls named their notes doc is
	// tied to it by the recap it posted, so a departed owner's handover keeps
	// a private conversation's notes in it (V-1209).
	recordingBusiness.NotesDocBackfill.Start(ctx)
	// Once per install: chat-thread follow choices made before a thread's
	// choice was a resource_follows row move there (store audit F5).
	chatThreadBusiness.FollowMove.Start(ctx)
	// Every start: the listed form of each template saved before it was kept,
	// so the Templates list never reads a payload (audit C11).
	marketplaceBusiness.StartListedFormBackfill(ctx)
	// Clients' verdicts kept only in client_reviews move into the approval
	// decisions, the one ledger (store audit F3); a second run adds nothing.
	approvalsBusiness.StartClientReviewMove(ctx)
	// Every start: the default notification setting for anyone in a direct or
	// group conversation who has none (groups someone was added to, and
	// direct conversations, before the fix), or they are never told of it.
	chatNotificationBusiness.StartChatSettingsRepair(ctx)
	// Every start, idempotent: transcripts of unrecorded calls from before
	// calls had an end get one (so they are listed, deletable and under
	// retention); ones linked to no conversation are counted in the log and
	// kept, since deleting them is the owner's decision (calls O3).
	liveKitBusiness.StartCallTranscriptRepair(ctx)
	// Every start: unlink any task whose GitHub issue or pull request is in a
	// repository its own project hasn't linked, and log each one.
	githubBusiness.StartTaskLinkRepair(ctx)
	// Every start: register each linked repository's webhook again, so one
	// registered before an event joined what it sends sends that too.
	githubBusiness.StartWebhookRefresh(ctx)
	githubBusiness.StartGitHubSyncWorker(business.SyncSignal, ctx)
	githubBusiness.StartGitHubImportWorker(ctx)

	// Start the batched workspace-memory extraction worker. Inert until an
	// admin enables the memory layer (self-gates on ai_settings every pass);
	// when on, it periodically extracts decisions/commitments/open-questions
	// from the channels, DMs/groups, and project threads that changed —
	// the streaming complement to the meeting-recap agent.
	aiBusiness.StartMemoryExtractionLoop(ctx)

	// Start the proactive memory digest worker. Inert until the memory layer
	// is enabled and email is configured; when on, it emails each user their
	// overdue commitments + stale open questions on their digest cadence.
	aiBusiness.StartMemoryDigestLoop(ctx)

	// Start the memory-grounded team-report agent. Inert until the memory
	// layer + team-report flag are enabled; when on, it posts a weekly
	// "state of the channel" report (decisions / commitments / open
	// questions, owner-attributed) into each active channel.
	aiBusiness.StartTeamReportLoop(ctx)

	// Start the proactive-nudge engine. Inert until AI + nudges are enabled;
	// when on, it periodically evaluates workspace state (overdue commitments,
	// stale open questions, …) and pushes short, actionable nudges to the
	// responsible user — persisted + delivered live over MQTT. This is the
	// "push" arm of the workspace AI.
	aiBusiness.StartNudgeLoop(ctx)

	// Rerun an agent's eval suite after the agent is edited. The harness has
	// always existed and only ever ran when somebody pressed the button, so the
	// pass rate in the agents list described whichever version was current the
	// last time a human remembered. Work is proportional to edits, not to time:
	// an untouched workspace costs nothing.
	agentBusiness.StartEvalWatch(ctx)

	// Audit retention. Inert unless AUDIT_RETENTION_DAYS is set, and present on
	// both editions because the audit log is not an AI feature.
	auditBusiness.StartRetentionSweep(ctx)
	// Fingerprint each completed month's evidence pack while its rows are still
	// intact. Started AFTER the retention sweep on purpose: the sweep is what
	// eventually redacts those rows, and the receipt is what records what the
	// pack said before it did.
	auditBusiness.StartEvidenceReceipts(ctx)

	// Start the email notification worker (no-op when RESEND_API_KEY is unset).
	notificationBusiness.StartEmailWorker(ctx)

	// Start the durable scheduler worker. It drains due scheduled_jobs
	// (reminders, scheduled messages, recurring digests) using a claim-based
	// queue safe across restarts and multiple replicas. Inert when no jobs
	// are due. Reminder delivery is wired via business/Command init().
	schedulerBusiness.StartWorker(ctx)
	// Automatic check-ins: each worker sweeps for due ones; each due time is
	// claimed by one UPDATE, so exactly one worker asks it.
	checkInBusiness.StartWorker(ctx)
	// Vacuum the links between tables' rows as they change, which Postgres 12
	// doesn't for a table that's mostly added to, so they stay quick to count.
	dataTableBusiness.StartLinkUpkeep(ctx)
	// Every registered sweep (business/Sweep): jobs register from their own
	// packages, so this one line starts them all. Inert until one registers.
	sweepBusiness.Jobs.StartAll(ctx)

	// Start the Workflow Builder engine. It subscribes to the workspace event
	// bus and runs admin-defined "when a message matches X → reply / create
	// task" rules. Inert until a workflow is created; rules hot-reload on edit.
	workflowBusiness.Start(ctx)

	// Start the live Slack bridge. Inert until an admin connects Slack and
	// links a channel.
	slackBridgeBusiness.Start()

	// Start the AI coworker mention responder. Subscribes to the same event
	// bus; when a user @mentions the automation bot in a channel, the bot
	// replies in that channel with a workspace-grounded answer scoped to the
	// mentioning user's visibility. Read-only (no write actions from a
	// mention); inert unless AI is enabled and the bot is actually mentioned.
	aicoworker.Start(ctx)

	// Start the AI Agent trigger runtime. It subscribes to the same event bus
	// (event + mention triggers) and runs a once-a-minute scheduler. Each agent
	// runs as its owner with per-call permission re-checks; inert until an
	// agent with a non-manual trigger is created, and only while AI is enabled.
	agentBusiness.StartTriggers(ctx)

	// Start the durable agent-task worker: it drives the ai_agent_tasks queue
	// (today, tasks assigned to an AI teammate) to completion, surviving
	// restarts, retrying transient faults, and posting status back as task
	// comments. Inert until a task is assigned to an agent, and only while AI
	// is enabled.
	agentBusiness.StartAgentTaskWorker(ctx)

	// Run this process's event listeners on the events an api-only replica
	// hands over (business/Webhook's hand-off). LAST, after every listener
	// above has registered: an event taken before one had would be
	// acknowledged without it.
	webhookBusiness.StartEventDrain(ctx)
}

// healthOnlyHandler is what a worker replica serves: the one route an
// orchestrator needs to know the process is alive, and nothing a client could
// use. Same path and same body as the API's /health so every probe that works
// against an api replica works unchanged against a worker.
func healthOnlyHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})
	return mux
}

func main() {
	// `go-one-camp journey` runs the end-to-end product check and exits.
	//
	// FIRST, before anything else in this function. The journey speaks HTTP to a
	// running instance like any other client, so it must not connect to Postgres,
	// start workers or bind a port: doing so would make the diagnostic depend on
	// the very things it exists to test, and would start a second set of workers
	// beside the server it is checking.
	//
	// A subcommand rather than a second binary because a customer builds one
	// image and runs it with compose. A tool they cannot reach is no tool at all,
	// and shipping a second static binary would roughly double an image this
	// project is deliberately careful to keep small.
	if runsAsClientSubcommand() {
		os.Exit(journey.Main())
	}

	//defer func() {
	//	if r := recover(); r != nil {
	//		helpers.MessageLogs.ErrorLog.Println("stacktrace from panic: \n" + string(debug.Stack()))
	//	}
	//}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Which half of the server this is. Read first and refused first: a typo
	// that quietly meant "all" would start a full API server on the replica
	// that was meant to be a worker, and everything below decides what to
	// start by asking this.
	role, err := helpers.CurrentServiceRole()
	if err != nil {
		helpers.LogErrorWithContext(ctx, "%v", err)
		os.Exit(1)
	}
	role = helpers.RoleForProcess(role, os.Args)
	// LogInfoWithContext, not MessageLogs: the logger is not initialised yet
	// this early in main, and a nil dereference here is a crash loop at boot.
	helpers.LogInfoWithContext(ctx, "Service role: %s (serves HTTP: %v, runs workers: %v)", role, role.ServesHTTP(), role.RunsWorkers())
	// An api-only replica runs no event listener (they start with the loops),
	// so the events its requests raise go to the workers, which run them
	// (business/Webhook's hand-off). From the first moment, before anything
	// can raise one.
	if !role.RunsWorkers() {
		webhookBusiness.HandEventsToWorkers()
	}

	// The SECOND place .env was loaded, and the second place a missing one killed
	// the process. Fixing only initializers/env left this one, so the container
	// still exited 1 — found by checking the exit code rather than the log output,
	// which showed a reassuring "using the configuration already in the
	// environment" immediately before it died.
	//
	// Same rule as env.LoadEnvVariables: a container is configured through its
	// environment and needs no file, but a developer with neither should be told
	// exactly that rather than left with a database error further down.
	if err := godotenv.Load(); err != nil {
		if !env.ConfiguredFromEnvironment() {
			helpers.LogErrorWithContext(ctx, "Error loading .env file, and no configuration in "+
				"the environment either. Locally: cp ./.sample.env ./.env. In a container: pass env_file.")
			os.Exit(1)
		}
	}

	cfg := Config{
		Port: os.Getenv("PORT"),
	}

	// Initialize OpenTelemetry
	shutdownTracer := otelInit.InitTracer()
	defer shutdownTracer()

	// Initialize Logger
	loggerInit.InitLogger()

	// Validate IMPORT_TOKEN_KEK round-trips. In production we refuse
	// to start if the dev fallback is still in place; in dev we log a
	// single-line warning and continue. This prevents a production
	// deploy from silently encrypting OAuth tokens with a publicly-
	// known dev key.
	if err := importModels.ValidateTokenEncryptionAtStartup(); err != nil {
		helpers.LogErrorWithContext(ctx,
			"Import token KEK validation failed: %+v", err)
		os.Exit(1)
	}

	// Validate AI_CONFIG_KEK round-trips. Same policy as the import KEK:
	// refuse to start in production with the dev fallback so AI provider
	// API keys are never encrypted with a publicly-known key.
	if err := aiModels.ValidateAIKeyEncryptionAtStartup(); err != nil {
		helpers.LogErrorWithContext(ctx,
			"AI config KEK validation failed: %+v", err)
		os.Exit(1)
	}

	// Validate TOTP_KEK. A DIFFERENT POLICY from the two above, deliberately: unset is a supported
	// configuration here — it means this deployment does not offer two-factor authentication, and
	// enrolment refuses with an actionable message rather than sealing anything. What this refuses to
	// start on is an unsubstituted template placeholder, which is not empty and therefore hashes into
	// a working key that is committed in vars/. Enrolment would succeed and every second factor would
	// be sealed with a public string, which looks like MFA to the user, the admin and any auditor.
	// Caught at boot because it has to be caught before anyone enrols: replacing it afterwards locks
	// each enrolled user out until an administrator resets their factor.
	if err := userModels.ValidateTOTPKeyEncryptionAtStartup(); err != nil {
		helpers.LogErrorWithContext(ctx,
			"TOTP KEK validation failed: %+v", err)
		os.Exit(1)
	}

	// connect to postgres
	dsn := os.Getenv("DSN")
	err = postgresInit.ConnectPostgres(ctx, dsn)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Cannot connect to db")
		os.Exit(1)
	}

	// Refuse to run against a database this build has outgrown.
	//
	// A deploy once shipped a binary needing migrations 133-137 against a schema at
	// 132. Nothing noticed: the server reported itself started and then logged the
	// same three "column does not exist" errors every five seconds forever, while
	// every durable agent run was dead, admin AI settings were silently replaced by
	// env defaults, and users got 500s. A schema mismatch means the code and the
	// data disagree about what exists, so the blast radius is unknowable — failing
	// here turns a silent permanent half-outage into a deploy that visibly fails.
	//
	// This only refuses when the database is POSITIVELY behind; an unreadable or
	// absent migration ledger warns and continues, so the check itself can never
	// take down a healthy server. ALLOW_SCHEMA_DRIFT=true overrides it.
	//
	// On a database no migration has reached yet it first waits for them: a
	// fresh install brings this server up before it migrates, and every seed
	// and claim below (the automation bot, the importer fixes' moment) would
	// otherwise fail once against the missing tables and never run again.
	if advisory, serr := postgresInit.VerifySchemaAtStartup(ctx); serr != nil {
		helpers.LogErrorWithContext(ctx, "Database schema check failed: %v", serr)
		os.Exit(1)
	} else if advisory != "" {
		helpers.LogErrorWithContext(ctx, "Database schema advisory: %s", advisory)
	}

	// Email startup diagnostic, printed once at boot so operators can see
	// whether transactional email is wired up. After the database connects:
	// a key saved in Admin > Email counts as much as RESEND_API_KEY.
	if on, line := emailService.BootLine(); on {
		helpers.LogInfoWithContext(ctx, "%s", line)
	} else {
		helpers.LogWarnWithContext(ctx, "%s", line)
	}

	// connect to minio object storage
	boolValueMinioSSl, err := strconv.ParseBool(os.Getenv("MINIO_SSL"))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "%v", err)
		os.Exit(1)
	}
	minioConfig := minioInit.MinoConfig{
		Endpoint:        os.Getenv("MINIO_HOST"),
		AccessKeyID:     os.Getenv("MINIO_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("MINIO_SECRET_ACCESS_KEY"),
		UseSSL:          boolValueMinioSSl,
	}

	err = minioInit.ConnectMinio(ctx, &minioConfig)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Cannot connect to mino")
		os.Exit(1)
	}

	// connect to Dgraph
	dgraphConfig := dgraphInit.DgraphConfig{
		Endpoint: os.Getenv("DGRAPH_HOST"),
		User:     os.Getenv("DGRAPH_USER"),
		Password: os.Getenv("DGRAPH_PASSWORD"),
	}

	err, conn := dgraphInit.ConnectDgraph(ctx, &dgraphConfig)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Cannot connect to dgraph err := %+v", err)
		os.Exit(1)
	}

	// connect to redis
	redisConfig := redisInit.RedisConnConfig{
		Host:     os.Getenv("REDIS_HOST"),
		Password: os.Getenv("REDIS_PASSWORD"),
		DB:       0,
	}
	err = redisInit.ConnectRedis(&redisConfig)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Cannot connect to redis err := %+v", err)
		os.Exit(1)
	}

	// connect to mqtt broker
	boolValueMqttCleanSession, err := strconv.ParseBool(os.Getenv("MQTT_CLEAN_SESSION"))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "%v", err)
		os.Exit(1)
	}
	mqttConfig := mqttInit.MqttConfig{
		Broker:       os.Getenv("MQTT_BROKER"),
		ClientID:     mqttInit.ProcessClientID(os.Getenv("MQTT_CLIENT_ID"), role),
		Username:     os.Getenv("MQTT_USERNAME"),
		CleanSession: boolValueMqttCleanSession,
		// A one-shot publishes what it changes and listens for nothing.
		PublishOnly: !role.ListensToBroker(),
	}

	err = mqttInit.ConnectMqtt(&mqttConfig)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Cannot connect to mqtt broker err := %+v", err)
		os.Exit(1)
	}

	// The broker asks this server before every subscription a person's client
	// makes, sending INTERNAL_SECRET (business/MqttAccess). Without a usable
	// secret every ask is refused, and nothing updates live.
	if secret := os.Getenv("INTERNAL_SECRET"); secret == "" || customMiddleware.WeakInternalSecret(secret) {
		helpers.LogErrorWithContext(ctx, "INTERNAL_SECRET is not set, or is a placeholder: the broker cannot ask who may subscribe to what, so nothing will update live (and docs and boards will not open). Set it in .env (make secrets) and restart.")
	}

	// connect to opensearch
	openSearchConfig := opensearchInit.OpenSearchConfig{
		Host:     os.Getenv("OS_HOST"),
		Username: os.Getenv("OS_USERNAME"),
		Password: os.Getenv("OS_PASSWORD"),
	}

	err = opensearchInit.ConnectOpenSearch(&openSearchConfig)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Cannot connect to open search err := %+v", err)
		os.Exit(1)
	}

	// The credential comes from the admin setting first and the mounted file
	// second, resolved in one place so boot and a later change in the admin
	// screen cannot disagree about which key is in use.
	firebaseConfig := &firebaseInit.FirebaseAppConfigStruct{
		FirebaseCredJSON: settingsBusiness.FirebaseCredentialJSON(),
	}

	// PUSH IS OPTIONAL, so a missing credential file must not stop the server.
	//
	// This used to exit. FIREBASE_CRED_PATH points at firebase-cred.json, a file the
	// distributed archive does not contain because those credentials belong to whoever
	// owns the mobile apps — so a self-hoster with no mobile app could not start OneCamp
	// at all, over a subsystem they had no use for.
	//
	// Everything else works without it. The feature registry reports push as
	// unavailable so the client can hide mobile-push-only controls. In-app
	// notification preferences stay: those are not Firebase.
	if err = firebaseInit.ConnectFirebase(firebaseConfig); err != nil {
		helpers.MessageLogs.InfoLog.Printf(
			"Push notifications disabled: could not initialise Firebase (%v). "+
				"Paste a service-account key in Admin then Notifications to enable "+
				"mobile push; everything else works without it.", err)
	}

	liveKitConfig := livekitInit.LiveKitConfigStruct{
		HostURL:   os.Getenv("LIVEKIT_HOST"),
		ApiKey:    os.Getenv("LIVEKIT_API_KEY_NAME"),
		ApiSecret: os.Getenv("LIVEKIT_API_PASS"),
		MinIoConfig: livekitInit.MinIoConfigStruct{
			Endpoint:        "http://minio:9000",
			AccessKeyID:     os.Getenv("MINIO_ACCESS_KEY_ID"),
			SecretAccessKey: os.Getenv("MINIO_SECRET_ACCESS_KEY"),
			BucketName:      helpers.UserUploadBucket(),
		},
	}

	// CALLS ARE OPTIONAL, so an unreachable LiveKit must not stop the server.
	//
	// This used to exit, and it made the DISTRIBUTED ARCHIVE UNBOOTABLE. ConnectLiveKit
	// does not merely build clients, it makes a real ListRooms call, and the shipped
	// compose file defines twelve services of which none is LiveKit — while the shipped
	// env template points LIVEKIT_HOST at http://livekit:7880. So on a stock customer
	// install this failed every time, the backend exited, and `restart: unless-stopped`
	// restarted it forever. Nothing in the product worked, over one optional feature.
	//
	// Now calling is the only thing that degrades. livekitInit.Available() re-probes on a
	// short TTL, so a LiveKit that starts after the backend, or returns after
	// maintenance, is picked up without a restart, and the client hides the call controls
	// while it is away.
	if err = livekitInit.ConnectLiveKit(&liveKitConfig); err != nil {
		helpers.MessageLogs.InfoLog.Printf(
			"Calls disabled: could not reach LiveKit at %q (%v). Run a LiveKit server and "+
				"set LIVEKIT_HOST, LIVEKIT_API_KEY_NAME and LIVEKIT_API_PASS to enable "+
				"audio/video calls; everything else works without it.",
			liveKitConfig.HostURL, err)
	}

	// Initialise AV scanning. CLAMAV_HOST controls whether the hook
	// is active; when unset every upload path treats the verdict as
	// "unknown" and proceeds (current behaviour). When configured,
	// every upload (chat, slack-import attachment, generic-import
	// attachment, profile pic, email logo) is scanned before the
	// MinIO write commits.
	if scanner, err := avscan.NewClamAVFromEnv(); err != nil {
		helpers.LogErrorWithContext(ctx, "AV scanner init failed (uploads will not be scanned): %+v", err)
	} else if scanner != nil {
		avscan.SetDefault(scanner)
		helpers.MessageLogs.InfoLog.Printf("AV scanner enabled via clamd (fail-open=%v)", avscan.FailOpen())
	} else {
		helpers.MessageLogs.InfoLog.Println("AV scanner not configured (CLAMAV_HOST unset); uploads will skip AV scan")
	}

	// Initialize AI service (non-blocking — AI is non-critical). Built before
	// a one-shot runs, as the store says it is (demoseed's agent reads it);
	// kept up to date below, by the server alone.
	err = ai.InitAIService()

	// A one-shot subcommand runs HERE, and only here (helpers.Subcommands,
	// oneshot.go): every store's client is connected, and nothing that makes
	// this process a server has started. Everything below is the server's:
	// the Redis expiry worker, the AI reconcile, the seeds and registries,
	// the loops, the port. A one-shot runs beside the live instance and
	// exits, so a worker in it would send mail or run an agent's task a
	// second time, and stop half-way when the command ends. Its role
	// (helpers.RoleOneShot) runs no loop and takes no share of the broker's
	// announcements either way; helpers/oneShotGuard_test.go holds main to
	// this line.
	if name, ok := helpers.OneShotOf(os.Args); ok {
		os.Exit(runOneShot(ctx, name, os.Args[2:]))
	}

	// The hosts on this server's own network an operator lets imports reach
	// (IMPORT_PRIVATE_HOSTS), read once by the server (a one-shot
	// imports nothing); a list it can't read stops the start.
	if warnings, err := importProvider.LoadPrivateHosts(ctx); err != nil {
		helpers.LogErrorWithContext(ctx, "%v", err)
		os.Exit(1)
	} else {
		for _, w := range warnings {
			helpers.LogWarnWithContext(ctx, "%s", w)
		}
	}

	// Keep this replica's AI service built from what the store says NOW, so a
	// provider or key saved on another replica reaches this one. Started right
	// after the build on purpose, so its baseline describes what was just built.
	aiBusiness.StartConfigReconcile(ctx)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "AI service initialization failed (non-critical): %v", err)
		// Don't exit — AI failure shouldn't prevent server startup
	} else if cfg := ai.GetConfig(); cfg != nil && cfg.Enabled {
		// Reconcile the OpenSearch k-NN index dimension with the resolved
		// embedding model NON-DESTRUCTIVELY. Closes the gap where the index
		// was created at the hardcoded 768 default but the configured
		// embedding model produces a different dimension. Never destroys
		// embedded content on boot — logs a warning instead so the operator
		// triggers a reindex from the admin panel.
		if err := opensearchInit.EnsureAIEmbeddingsIndexDimension(ctx, cfg.EmbeddingDimension()); err != nil {
			helpers.LogErrorWithContext(ctx, "AI embeddings index dimension reconcile failed (non-critical): %v", err)
		}
	}

	// Redis's expired-key events, consumed by the server alone.
	redisInit.InitRedisExpiryWorker()

	// EVERYTHING BELOW THIS LINE, DOWN TO THE LOOPS, IS NEEDED BY EVERY ROLE.
	// A request can run an agent synchronously, so the process answering it
	// needs the command catalog, the bot identity and the MCP registry exactly
	// as much as a worker does. They are seeds and registries, not loops: each
	// is idempotent and takes its state from the store.
	// Links an older server kept in the clear, or wrote after the migrations
	// ran and before this one started, leave the clear before any request
	// looks one up by its hash. Idempotent.
	linkSecretModel.HashLeftInClearAtStart(ctx)
	// Wire the application context for the command framework's async paths
	// (deferred reminders, external app callbacks) and seed the built-in
	// slash command catalog so the composer typeahead has commands to show.
	commandBusiness.SetAppContext(ctx)
	commandBusiness.SeedBuiltinCommands(ctx)
	// Reconcile installed marketplace apps with current templates (e.g. Giphy
	// was previously installed as "external"; it is now a built-in). Self-heals
	// drift so existing workspaces don't need a reinstall.
	commandBusiness.ReconcileInstalledApps(ctx)
	// Seed the shared automation bot user (Postgres + Dgraph). This is the
	// single identity that webhooks and the workflow engine post AS, so
	// automated messages carry a recognizable bot name/avatar and a single
	// audit principal instead of impersonating the human who configured them.
	// Idempotent; safe across restarts and replicas.
	if _, err := userBusiness.EnsureAutomationBot(ctx); err != nil {
		helpers.MessageLogs.ErrorLog.Printf("Failed to seed automation bot: %v", err)
	}
	// Once per install, before any import runs here: when each importer fix
	// (business/Import importFixes) first ran, so the imports first run before
	// can be told apart. Every replica asks; the first wins.
	if err := importBusiness.ClaimImportFixes(ctx); err != nil {
		helpers.MessageLogs.ErrorLog.Printf("Failed to record when the importer fixes first ran: %v", err)
	}
	// Build the MCP tool registry from admin-registered external servers and
	// register their tools into the shared AI tool registry, so agents can call
	// them like native tools. Inert until an MCP server is registered.
	mcpBusiness.Start(ctx)

	// The loops. Only a replica that runs workers starts them; see
	// helpers.ServiceRole for what an api-only replica does instead.
	if role.RunsWorkers() {
		startBackgroundLoops(ctx)
	}

	// Cleanup resources when main exits (LIFO order: this runs before signal.NotifyContext stop)
	defer func() {
		helpers.MessageLogs.InfoLog.Println("Cleaning up resources...")

		// Work handed off by requests and not done yet finishes before any
		// store it uses closes (the broker, the graph, Postgres, Redis), or it
		// would be lost with them (helpers.SettleBackground).
		if busy := helpers.SettleBackground(15 * time.Second); len(busy) > 0 {
			helpers.LogErrorWithContext(ctx, "Still running at shutdown, and cut off: %v", busy)
		}

		// Close MQTT connection
		if mqttInit.MqttClient != nil {
			mqttInit.MqttClient.Disconnect(250)
			helpers.MessageLogs.InfoLog.Println("MQTT disconnected")
		}

		// Close Dgraph connection
		if conn != nil {
			if err := conn.Close(); err != nil {
				helpers.LogErrorWithContext(ctx, "Failed to close Dgraph connection: %v", err)
			} else {
				helpers.MessageLogs.InfoLog.Println("Dgraph connection closed")
			}
		}

		// Close Postgres connection
		if postgresInit.DBConn.SqlDB != nil {
			if err := postgresInit.DBConn.SqlDB.Close(); err != nil {
				helpers.LogErrorWithContext(ctx, "Failed to close Postgres connection: %v", err)
			} else {
				helpers.MessageLogs.InfoLog.Println("Postgres connection closed")
			}
		}

		// Close Redis connection
		if redisInit.RedisClient != nil {
			if err := redisInit.RedisClient.Close(); err != nil {
				helpers.LogErrorWithContext(ctx, "Failed to close Redis connection: %v", err)
			} else {
				helpers.MessageLogs.InfoLog.Println("Redis connection closed")
			}
		}
	}()

	// Initialise OAuth. A sign-in method that can't be set up stays off and the
	// server starts regardless, so the log is where an admin learns why its
	// button answers with an error. Both of these used to be thrown away.
	if err := oauth.InitOAuth(); err != nil {
		helpers.LogErrorWithContext(ctx, "Google sign-in init: %v", err)
	}
	if err := oauth.InitGenericOIDC(); err != nil {
		helpers.LogErrorWithContext(ctx, "OIDC init (issuer %q): %v; OIDC sign-in is unavailable until this is fixed and the API restarts",
			os.Getenv("OIDC_ISSUER_URL"), err)
	}
	if err := oauth.InitLDAP(); err != nil {
		helpers.LogErrorWithContext(ctx, "LDAP init: %v", err)
	}
	if err := saml.InitSAML(); err != nil {
		helpers.LogErrorWithContext(ctx, "Failed to initialize SAML: %v", err)
	}
	// Passwords off and nothing else set up: members can't get in. Said at
	// boot, as the admin's system check says it too.
	if problem := authController.NoWayInProblem(ctx); problem != "" {
		helpers.LogWarnWithContext(ctx, "Sign-in: %s", problem)
	}

	// NOTE: Admin user creation is handled via POST /auth/admin-setup endpoint.
	// It properly creates both users + admin_users rows, and hashes the password.
	// Do NOT auto-seed admin_users here — it creates orphan records.

	// Publish the governed MCP tools before serving.
	//
	// FATAL ON FAILURE, and that is the point. Registration is where each tool's
	// authority declaration is checked against the real tool registry: that the tool
	// exists, that the argument it says names its target really is one of its
	// parameters, that its declared behaviour matches. A failure here means a tool
	// would be published without a correct authority rule, so refusing to start is
	// the only safe answer — the alternative is a running server whose MCP catalogue
	// depends on how far startup got.
	if err := mcpServerBusiness.RegisterBridgedTools(); err != nil {
		helpers.LogErrorWithContext(ctx, "governed MCP tools failed to register: %v", err)
		os.Exit(1)
	}
	// The public API's operations, published as governed tools beside them: one
	// declaration is a /v1 route and a tool (business/MCPServer PublishOps), and
	// an op that can't be published stops startup for the same reason.
	if err := mcpServerBusiness.PublishOps(); err != nil {
		helpers.LogErrorWithContext(ctx, "the API's operations failed to publish as MCP tools: %v", err)
		os.Exit(1)
	}

	// Housekeeping for ai_pending_actions, which nothing was running.
	//
	// Two sweeps. Expiring overdue proposals is tidiness — the open-actions list already
	// filters on expires_at, so nothing was broken, but a row's status never became
	// true. The second sweep is not tidiness: a row stuck in 'executing' is read as
	// "already applied", and only the process that claimed it could move it out. A
	// server killed mid-write therefore blocked that exact call forever, answering every
	// later retry with a success that never happened. Affects the in-app approval path
	// identically, which is why it is one generic sweep rather than an MCP concern.
	//
	// Not fatal and not blocking: it is a background reconciler, and a workspace with no
	// pending actions never notices it.
	if role.RunsWorkers() {
		mcpServerBusiness.StartPendingActionHousekeeping()
	}

	app := &Application{
		Config: cfg,
		Role:   role,
	}

	err = app.Serve(ctx)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "%v", err)
		os.Exit(1)
	}

	helpers.MessageLogs.InfoLog.Println("Server exited cleanly")
}
