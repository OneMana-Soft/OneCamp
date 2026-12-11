// Package storesdown takes the stores away from a unit test: the graph,
// Postgres and Redis are pointed at an address where nothing listens until
// the test ends, so every read and write of them fails as it does when one is
// down, and a test can check what a handler answers the asker then (the
// server's fault: a 5xx to try again, never the asker's 4xx). It never ships.
package storesdown

import (
	"testing"
	"time"

	"github.com/dgraph-io/dgo/v230"
	"github.com/dgraph-io/dgo/v230/protos/api"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
)

// nowhere is an address where nothing listens.
const nowhere = "127.0.0.1:1"

// Use takes the graph, Postgres and Redis down until t ends.
func Use(t *testing.T) {
	t.Helper()
	conn, err := grpc.NewClient(nowhere, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig("postgres://down@" + nowhere + "/down?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cfg)
	rdb := redis.NewClient(&redis.Options{Addr: nowhere, DialTimeout: time.Second, MaxRetries: -1})

	graph, pg, cache := dgraphInit.DgraphClient, *postgresInit.DBConn, redisInit.RedisClient
	dgraphInit.DgraphClient = dgo.NewDgraphClient(api.NewDgraphClient(conn))
	postgresInit.DBConn.SqlDB, postgresInit.DBConn.DBTimeout = db, 3*time.Second
	redisInit.RedisClient = rdb
	t.Cleanup(func() {
		dgraphInit.DgraphClient, *postgresInit.DBConn, redisInit.RedisClient = graph, pg, cache
		_ = conn.Close()
		_ = db.Close()
		_ = rdb.Close()
	})
}
