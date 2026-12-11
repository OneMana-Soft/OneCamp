//go:build integration

package business_test

// Live Rows under load (notion-db-16): writers change rows while viewers
// hold the table open, against Postgres 12 with every migration. The
// server's MQTT client hands each message on the table's topic to every
// viewer, as the broker fans it out; each viewer does what an open grid does
// (lib/tables/useTableRows): it lets a burst of messages settle for 50 ms
// after its last message (HEARD_SETTLE_MS), and at most 250 ms after its
// first (HEARD_MAX_MS: a steady stream is still read), then reads the rows
// the burst named, by id and for the cells named, over HTTP with its own
// access (GET rows?ids=&fields=, the normal permissioned read; the message
// holds no value to trust). The writers together stream faster than a burst
// settles (a message every 20 ms or so), so it is the viewers' longest wait
// (250 ms) that ends each burst and makes write -> seen a write's delay (its
// write, its burst's wait, one read), not the run's length. Each writer's
// 60 ms gap between its writes only paces the run, so that it lasts seconds.
// (A viewer with no longest wait read the run in one burst, or a few, so the
// latency was the run's length: CODE-REVIEWER-856; with the gap kept and the
// longest wait removed, 3 bursts a viewer and p95 over 1 s: CODE-REVIEWER-858.)
// Held: one message a write, every viewer sees every write's value, more
// than one burst a viewer, a viewer reads at most once a burst it heard (so
// at most once a write), no value rides the topic, and a write shows in
// every open view within 2 s at the 95th percentile. Reported: the
// write-to-seen latency (p50, p95, max), the bursts a viewer, and the
// server's reads a write.
//
// Small every run (4 writers x 6 viewers x 25 writes each: about 2 s of
// writes). With LOAD_RUN=1 it runs as large as $LOAD_WRITERS x $LOAD_VIEWERS x
// $LOAD_WRITES (8 x 24 x 100 unless set: 800 writes, 19,200 views of
// one, about 7 s of writes on Postgres 12), under heavy.sh as ONE integration suite
// beside no other. With $LOAD_OUT set, either size writes its report, with
// the machine's facts, there (a passing run's log holds no t.Log).
// Run: integ_rel.sh <worktree> <log> '^TestLiveRowsUnderWritersAndViewers$' with PKGS='./business/DataTable/'

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dataTable "github.com/akashc777/OneCamp/business/DataTable"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
	MQTT "github.com/eclipse/paho.mqtt.golang"
	"github.com/google/uuid"
)

// aValue is a value the load's writers write (w<writer>-<n>).
var aValue = regexp.MustCompile(`"w[0-9]+-[0-9]+"`)

// liveSettle is how long a viewer lets a burst settle after its last message: the web's HEARD_SETTLE_MS.
const liveSettle = 50 * time.Millisecond

// liveMaxWait is the longest a burst waits after its first message, however steady the stream: the web's HEARD_MAX_MS.
const liveMaxWait = 250 * time.Millisecond

// writeGap is how long each writer waits between its writes: it paces the
// run, so that it lasts seconds. The writers together still stream faster
// than a burst settles, so the bursts end at their longest wait (liveMaxWait),
// which is what makes write -> seen a write's delay, not the run's length.
const writeGap = 60 * time.Millisecond

// liveFanout is the server's MQTT client for the load: every publish on the
// table's topic goes to each viewer, as the broker delivers it, and on to
// the recorder, which answers it as the server's client does.
type liveFanout struct {
	MQTT.Client
	topic   string
	viewers []chan []byte
}

func (f *liveFanout) Publish(topic string, qos byte, retained bool, payload interface{}) MQTT.Token {
	if b, ok := payload.([]byte); ok && topic == f.topic {
		for _, v := range f.viewers {
			v <- append([]byte(nil), b...)
		}
	}
	return f.Client.Publish(topic, qos, retained, payload)
}

// loadSize is a size of the load from the environment, or its default.
func loadSize(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return def
}

// liveViewer is one open grid: what it heard, read and saw.
type liveViewer struct {
	id     uuid.UUID
	in     chan []byte
	heard  int
	reads  int
	bursts int                      // the bursts it read: each settled, or waited its longest
	seen   map[string]time.Duration // a value written, and how long after its write this viewer had it
	errs   []string
	values int64 // how many values it has seen (atomic: the test waits on it)
}

// run is the viewer's grid until stop: each burst settles (or waits its
// longest), then one read of the rows it named, by id, for the field the
// writers change.
func (v *liveViewer) run(table, field uuid.UUID, started *sync.Map, stop <-chan struct{}) {
	named := map[string]bool{}
	var settle, longest <-chan time.Time
	for {
		select {
		case <-stop:
			return
		case raw := <-v.in:
			v.heard++
			var m struct {
				Data struct {
					Action string `json:"action"`
					Row    string `json:"row_id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &m); err != nil || m.Data.Action != "updated" || m.Data.Row == "" {
				v.errs = append(v.errs, "a message that isn't a cell's update: "+string(raw))
				continue
			}
			named[m.Data.Row] = true
			settle = time.After(liveSettle) // the burst settles from its last message
			if longest == nil {
				longest = time.After(liveMaxWait) // and is read at most liveMaxWait after its first
			}
		case <-settle:
			settle, longest = nil, nil
			v.read(table, field, named, started)
			named = map[string]bool{}
		case <-longest:
			settle, longest = nil, nil
			v.read(table, field, named, started)
			named = map[string]bool{}
		}
	}
}

// read is one burst's read: the rows it named, by id, for the field the
// writers change, and the values it brings that this viewer hadn't seen.
func (v *liveViewer) read(table, field uuid.UUID, named map[string]bool, started *sync.Map) {
	v.bursts++
	ids := make([]string, 0, len(named))
	for id := range named {
		ids = append(ids, id)
	}
	// A read by id names at most 500 rows (ParseIDs), as the web's does
	// (services/tableService byIds): a bigger burst reads in parts.
	var rows []map[string]any
	failed := false
	for len(ids) > 0 && !failed {
		part := ids[:min(500, len(ids))]
		ids = ids[len(part):]
		v.reads++
		code, got, msg, err := readCellsOverHTTP(table, v.id, "ids="+strings.Join(part, ",")+"&fields="+field.String())
		if err != nil || code != 200 {
			v.errs = append(v.errs, fmt.Sprintf("a read by id: %d %s %v", code, msg, err))
			failed = true
		}
		rows = append(rows, got...)
	}
	at := time.Now()
	for _, r := range rows {
		val, _ := r[field.String()].(string)
		if s, ok := started.Load(val); ok {
			if _, had := v.seen[val]; !had {
				v.seen[val] = at.Sub(s.(time.Time))
			}
		}
	}
	atomic.StoreInt64(&v.values, int64(len(v.seen)))
}

func TestLiveRowsUnderWritersAndViewers(t *testing.T) {
	writers, viewers, each := 4, 6, 25
	if os.Getenv("LOAD_RUN") == "1" {
		writers, viewers, each = loadSize("LOAD_WRITERS", 8), loadSize("LOAD_VIEWERS", 24), loadSize("LOAD_WRITES", 100)
	}
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	integration.SetupDgraph(t)

	people := make([]uuid.UUID, writers+viewers)
	for i := range people {
		people[i] = uuid.New()
		if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
			INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2 || '@example.test', $2, $2, NOW(), NOW())`, people[i], fmt.Sprintf("load-%d-%s", i, people[i].String()[:6])); err != nil {
			t.Fatalf("seed a person: %v", err)
		}
	}
	owner := dataTable.Actor{UserID: people[0]}
	table, err := dataTable.CreateTable(ctx, dataTable.TableInput{Name: "Live load", Visibility: "workspace"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	field, err := dataTable.CreateField(ctx, table.Id, dataTable.FieldInput{Name: "Status", Type: "text"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	// Each writer's rows, its own (one write a row: every value written is a row's last).
	rows := make([][]uuid.UUID, writers)
	for at := 0; at < writers*each; at += 100 {
		n := min(100, writers*each-at)
		made, err := dataTable.Batch(ctx, table.Id, dataTable.BatchInput{Create: make([]dataTable.RowInput, n)}, owner)
		if err != nil || len(made.Created) != n {
			t.Fatalf("the load's rows: %v", err)
		}
		for i, r := range made.Created {
			rows[(at+i)/each] = append(rows[(at+i)/each], r.Id)
		}
	}

	rec := integration.RecordMqtt(t)
	fan := &liveFanout{Client: rec, topic: helpers.GetMqttTopicForTable(table.Id.String())}
	open := make([]*liveViewer, viewers)
	for i := range open {
		open[i] = &liveViewer{id: people[writers+i], in: make(chan []byte, writers*each+16), seen: map[string]time.Duration{}}
		fan.viewers = append(fan.viewers, open[i].in)
	}
	integration.UseMqttClient(t, fan)

	var started sync.Map // a value written -> when its write began
	stop := make(chan struct{})
	var looking sync.WaitGroup
	for _, v := range open {
		looking.Add(1)
		go func() { defer looking.Done(); v.run(table.Id, field.Id, &started, stop) }()
	}

	// The writers: a person in the app, an AI agent and an automation, in turn.
	// Each waits writeGap between its writes, the writers' starts spread
	// across one gap: together a steady stream of at most writers/writeGap a
	// second (67 for the small run, 133 for the large; less the writes' own
	// time), a message every 20 ms or so, faster than a burst settles: the
	// bursts end at their longest wait (liveMaxWait), as on an open view under
	// an automation's or an agent's stream.
	kinds := []rowLedger.ActorKind{"", rowLedger.ActorAgent, rowLedger.ActorAutomation}
	var writing sync.WaitGroup
	var failed sync.Map
	begin := time.Now()
	for w := 0; w < writers; w++ {
		writing.Add(1)
		go func() {
			defer writing.Done()
			who := dataTable.Actor{UserID: people[w], Kind: kinds[w%len(kinds)]}
			time.Sleep(writeGap * time.Duration(w) / time.Duration(writers))
			for k, row := range rows[w] {
				if k > 0 {
					time.Sleep(writeGap)
				}
				val := fmt.Sprintf("w%d-%d", w, k)
				started.Store(val, time.Now())
				if _, err := dataTable.PatchRow(ctx, table.Id, row, map[string]interface{}{field.Id.String(): val}, who); err != nil {
					failed.Store(val, err.Error())
				}
			}
		}()
	}
	writing.Wait()
	wrote := time.Since(begin)
	failed.Range(func(k, v any) bool { t.Errorf("write %v: %v", k, v); return true })

	// Every viewer has every value, or 15 s pass.
	total := writers * each
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && slices.ContainsFunc(open, func(v *liveViewer) bool { return atomic.LoadInt64(&v.values) < int64(total) }) {
		time.Sleep(20 * time.Millisecond)
	}
	close(stop)
	looking.Wait()

	var all []time.Duration
	reads, heard, bursts, fewest, most := 0, 0, 0, total, 0
	for i, v := range open {
		for _, e := range v.errs {
			t.Errorf("viewer %d: %s", i, e)
		}
		if len(v.seen) != total {
			t.Errorf("viewer %d saw %d of %d writes", i, len(v.seen), total)
		}
		if v.heard != total {
			t.Errorf("viewer %d heard %d messages for %d writes: want one a write", i, v.heard, total)
		}
		if v.reads > v.heard {
			t.Errorf("viewer %d read %d times for %d messages: want at most one read a burst (of up to 500 rows)", i, v.reads, v.heard)
		}
		// One burst for the whole run would make write -> seen the run's length.
		if v.bursts < 2 {
			t.Errorf("viewer %d read the whole run in %d burst(s): want many, so the latency is a write's", i, v.bursts)
		}
		reads += v.reads
		heard += v.heard
		bursts += v.bursts
		fewest, most = min(fewest, v.bursts), max(most, v.bursts)
		for _, d := range v.seen {
			all = append(all, d)
		}
	}
	// No value rides the topic, under load as in one write.
	for _, p := range rec.All() {
		if p.Topic == fan.topic && aValue.Match(p.Payload) {
			t.Errorf("a live message carries a value: %s", p.Payload)
		}
	}
	if len(all) == 0 {
		t.Fatal("no viewer saw a write")
	}
	slices.Sort(all)
	at := func(q float64) time.Duration { return all[min(len(all)-1, int(q*float64(len(all))))] }
	p50, p95 := at(0.50), at(0.95)
	report := fmt.Sprintf("Live Rows load (notion-db-16), %s\n"+
		"writers %d x viewers %d x writes each %d = %d writes in %s (%.0f writes/s; each writer waits %s between its writes)\n"+
		"write -> seen in an open view: p50 %s, p95 %s, max %s (%d views of a write; a write's delay: its write, its burst's wait, one read)\n"+
		"bursts a viewer: %.1f (fewest %d, most %d), %.1f writes a burst (a burst settles %s after its last message, read at most %s after its first)\n"+
		"server reads by id: %d for %d writes = %.2f a write (%.3f a write a viewer; at most 1)\n"+
		"messages heard: %d (%d a viewer, one a write)\n"+
		"machine: %d CPUs, GOMAXPROCS %d, %s/%s\n",
		time.Now().UTC().Format(time.RFC3339), writers, viewers, each, total, wrote.Round(time.Millisecond), float64(total)/wrote.Seconds(), writeGap,
		p50.Round(time.Millisecond), p95.Round(time.Millisecond), all[len(all)-1].Round(time.Millisecond), len(all),
		float64(bursts)/float64(viewers), fewest, most, float64(heard)/float64(max(1, bursts)), liveSettle, liveMaxWait,
		reads, total, float64(reads)/float64(total), float64(reads)/float64(total*viewers),
		heard, heard/viewers, runtime.NumCPU(), runtime.GOMAXPROCS(0), runtime.GOOS, runtime.GOARCH)
	t.Log("\n" + report)
	if out := os.Getenv("LOAD_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(report), 0o644); err != nil {
			t.Errorf("write the report: %v", err)
		}
	}
	if p95 > 2*time.Second {
		t.Errorf("a write shows in an open view in %s at the 95th percentile, want within 2 s", p95)
	}
}
