package core

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type plantQueryTrace struct{ queries []pgx.TraceQueryStartData }

func (p *plantQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	p.queries = append(p.queries, q)
	return ctx
}
func (*plantQueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type plantPlanNode struct {
	Node  string `json:"Node Type"`
	Loops int    `json:"Actual Loops"`
	Plans []plantPlanNode
}

// The fixture repeats this check at three and thirty campaigns. A single SQL
// statement can still execute its inner scan once for every input row.
func TestPlantProjectionPlans(t *testing.T) {
	if os.Getenv("CAIRN_PLANT_FIXTURE_DIR") == "" {
		t.Skip("requires the populated Plant performance fixture")
	}
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" || dsn != os.Getenv("CAIRN_DATABASE_URL") {
		t.Fatal("disposable store required")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn, Channel{Operator: true, Principal: "fixture-plant"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	capture := &plantQueryTrace{}
	cfg.ConnConfig.Tracer = capture
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	store.pool.Close()
	store.pool = pool
	f, err := store.ReadSwarmPlant(ctx, "fixture:plant")
	if err != nil || f.Total != 100 {
		t.Fatalf("seeded read %d %v", f.Total, err)
	}
	if len(f.Attention.Rows) == 0 || len(f.Attention.Pairs) == 0 || len(f.Attention.Waits) == 0 {
		t.Fatal("N2 and N9 need visible objects in the plan fixture")
	}
	queries := append([]pgx.TraceQueryStartData(nil), capture.queries...)
	t.Logf("Plant N1/N2/N9 SQL statements %d", len(queries))
	tx, err := store.beginSwarmRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	explained := 0
	for _, q := range queries {
		if strings.Contains(q.SQL, "set_config(") {
			if _, err := tx.Exec(ctx, q.SQL, q.Args...); err != nil {
				t.Fatal(err)
			}
			continue
		}
		statement := strings.ToUpper(strings.TrimSpace(q.SQL))
		if !strings.HasPrefix(statement, "WITH") && !strings.HasPrefix(statement, "SELECT") {
			continue
		}
		explained++
		var raw []byte
		if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE,FORMAT JSON) "+q.SQL, q.Args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct{ Plan plantPlanNode }
		if err = json.Unmarshal(raw, &plans); err != nil {
			t.Fatal(err)
		}
		var check func(plantPlanNode)
		check = func(n plantPlanNode) {
			if n.Loops > 1 {
				t.Errorf("%s repeated %d times in %.75s", n.Node, n.Loops, strings.TrimSpace(q.SQL))
			}
			for _, child := range n.Plans {
				check(child)
			}
		}
		check(plans[0].Plan)
	}
	if explained < 4 {
		t.Fatalf("captured only %d collection projections", explained)
	}
	t.Logf("N1/N2/N9 projections explained %d; every executed node at most one loop", explained)
}
