package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
)

type casesFile struct {
	Version int               `json:"version"`
	Cluster string            `json:"cluster"`
	Job     string            `json:"job"`
	Cases   []service.POCCase `json:"cases"`
}

func main() {
	casesPath := flag.String("cases", "tools/poc/cases.json", "POC case file")
	outDir := flag.String("out", "/tmp/poc", "output directory")
	clusterID := flag.String("cluster", os.Getenv("TEST_CLUSTER_ID"), "cluster param")
	jobID := flag.String("job", os.Getenv("TEST_JOB_ID"), "job id")
	schemePath := flag.String("scheme", "", "local cluster scheme JSON (management API stand-in)")
	flag.Parse()

	if *schemePath == "" || *clusterID == "" || *jobID == "" {
		slog.Error("need -scheme, -cluster and -job (or TEST_CLUSTER_ID/TEST_JOB_ID)")
		os.Exit(2)
	}

	raw, err := os.ReadFile(*schemePath)
	if err != nil {
		slog.Error("read scheme failed", "error", err)
		os.Exit(2)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		slog.Error("listen failed", "error", err)
		os.Exit(2)
	}
	mgmt := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/clusters/scheme" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	})}
	go func() { _ = mgmt.Serve(ln) }()
	defer func() { _ = mgmt.Close() }()

	if os.Getenv("TAP_COLLECTOR_REGISTRY_PATH") == "" {
		_ = os.Setenv("TAP_COLLECTOR_REGISTRY_PATH", "collector-registry.json")
	}
	cfg, err := config.Load()
	if err != nil {
		slog.Error("load config failed", "error", err)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	mgr := cluster.NewManager("http://"+ln.Addr().String(), cfg.ManagementCacheTTL)
	if err := mgr.InitialFetch(ctx); err != nil {
		slog.Error("initial cluster fetch failed", "error", err)
		os.Exit(2)
	}
	esMgr := repository.NewClientManager(mgr)
	qsvc := service.NewQueryService(cfg, esMgr, mgr)

	caseRaw, err := os.ReadFile(*casesPath)
	if err != nil {
		slog.Error("read cases failed", "error", err)
		os.Exit(2)
	}
	var file casesFile
	if err := json.Unmarshal(caseRaw, &file); err != nil {
		slog.Error("parse cases failed", "error", err)
		os.Exit(2)
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		slog.Error("mkdir failed", "error", err)
		os.Exit(2)
	}
	reports := make([]service.POCReport, 0, len(file.Cases))
	for _, c := range file.Cases {
		fp, err := os.Create(filepath.Join(*outDir, c.Name+".ndjson"))
		if err != nil {
			slog.Error("create dump failed", "error", err)
			os.Exit(2)
		}
		rep, err := service.RunPOCCase(ctx, qsvc, *clusterID, *jobID, c, fp)
		_ = fp.Close()
		if err != nil {
			slog.Error("case failed", "case", c.Name, "error", err)
			os.Exit(1)
		}
		reports = append(reports, rep)
		slog.Info("case done",
			"case", rep.Case, "records", rep.Records, "branches", rep.Branches,
			"pit_opens", rep.PITOpens, "search_calls", rep.SearchCalls, "elapsed_ms", rep.ElapsedMs)
	}
	out, _ := json.MarshalIndent(reports, "", "  ")
	if err := os.WriteFile(filepath.Join(*outDir, "report.json"), out, 0o644); err != nil {
		slog.Error("write report failed", "error", err)
		os.Exit(2)
	}
	fmt.Println("report:", filepath.Join(*outDir, "report.json"))
}
