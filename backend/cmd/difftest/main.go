// difftest 是 JobLens 后端合并 Phase 0 的双跑对拍 CLI：
// 同一批用例分别请求 baseline（Python 后端）与 target（Go 单体），
// 归一化比对 HTTP 响应（JSON / NDJSON 逐帧），输出逐用例报告。
//
// 用法：
//
//	difftest -cases tools/difftest/cases.json \
//	         -baseline http://127.0.0.1:8000 \
//	         [-target http://127.0.0.1:8080] \
//	         [-out report.json] \
//	         [-token XXX -job 172.0 -cluster htcondor01] \
//	         [-var key=value ...] [-timeout 60s]
//
// 退出码：0 = 无 fail/error（skip 不阻断，单独统计）；1 = 存在 fail/error。
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/joblens/tap/internal/difftest"
)

func main() {
	os.Exit(run())
}

func run() int {
	var (
		casesPath = flag.String("cases", "", "用例清单 JSON 文件路径（必填）")
		baseline  = flag.String("baseline", "", "Python 基线地址，如 http://127.0.0.1:8000（必填）")
		target    = flag.String("target", "", "Go 目标地址；缺省时指向 -baseline 做 Phase 0 自检")
		out       = flag.String("out", "", "报告 JSON 输出路径；缺省只打印摘要")
		token     = flag.String("token", envOr("DIFFTEST_TOKEN", ""), "share token 占位符 {token} 的值（env: DIFFTEST_TOKEN）")
		job       = flag.String("job", envOr("DIFFTEST_JOB", ""), "job 占位符 {job} 的值（env: DIFFTEST_JOB）")
		cluster   = flag.String("cluster", envOr("DIFFTEST_CLUSTER", ""), "cluster 占位符 {cluster} 的值（env: DIFFTEST_CLUSTER）")
		timeout   = flag.Duration("timeout", 60*time.Second, "单请求超时（流式用例可调大）")
	)
	var extraVars multiFlag
	flag.Var(&extraVars, "var", "额外占位符变量 key=value，可重复")
	flag.Parse()

	if *casesPath == "" || *baseline == "" {
		flag.Usage()
		return 1
	}

	vars := map[string]string{}
	for k, v := range map[string]string{
		"token":   *token,
		"job":     *job,
		"cluster": *cluster,
	} {
		if v != "" {
			vars[k] = v
		}
	}
	for k, v := range extraVars {
		vars[k] = v
	}

	cases, err := difftest.LoadCases(*casesPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "difftest: load cases: %v\n", err)
		return 1
	}

	rep := difftest.Run(cases, difftest.Options{
		Baseline: *baseline,
		Target:   *target,
		Client:   &http.Client{},
		Vars:     vars,
		Timeout:  *timeout,
	})

	fmt.Print(difftest.SummaryText(rep))

	if *out != "" {
		if err := difftest.WriteReportFile(*out, rep); err != nil {
			fmt.Fprintf(os.Stderr, "difftest: write report: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "report written to %s\n", *out)
	}

	if rep.HasBlocking() {
		return 1
	}
	return 0
}

// envOr 读取环境变量，为空时回退默认值。
func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// multiFlag 支持重复出现的 -var key=value 标志。
type multiFlag map[string]string

func (m *multiFlag) String() string {
	if m == nil || *m == nil {
		return ""
	}
	return fmt.Sprint(map[string]string(*m))
}

func (m *multiFlag) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("-var expects key=value, got %q", v)
	}
	if *m == nil {
		*m = multiFlag{}
	}
	(*m)[k] = val
	return nil
}
