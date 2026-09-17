from __future__ import annotations

import hashlib
import json
from typing import Final, TypedDict


class LocaleIntro(TypedDict):
    intro: str
    fields: dict[str, str]
    collection: str
    api_usage: str
    polling: str


class EndpointIntro(TypedDict):
    method: str
    path: str
    params: list[str]


class DataIntro(TypedDict):
    zh: LocaleIntro
    en: LocaleIntro
    endpoints: list[EndpointIntro]


FIELD_ALIASES: Final[dict[str, str]] = {
    "cpu": "data.summary.cpuPercent",
    "mem": "data.summary.mem_rss_kb",
    "io_bytes": "data.job_total.rchar",
    "metadata_ops": "data.job_metadata_ops_rate",
}

DATA_INTRO: Final[DataIntro] = {
    "zh": {
        "intro": (
            "JobLens 是面向 HTC/HPC 作业的监控与分享服务，用于查看作业级 CPU、内存、"
            "I/O、元数据操作和网络连接等运行指标。底层数据来自节点侧 /proc 与 eBPF 采集，"
            "适合排查高通量计算作业和集群作业的资源行为。"
        ),
        "fields": FIELD_ALIASES,
        "collection": (
            "以下按 JobLens 源码口径解释所有公开别名，实际字段取决于部署版本和启用的采集器。\n"
            "路径中的 data 是每条原始采集记录的载荷，不是分享响应的 data.records 容器；"
            "TAP 可能将路径扁平化为带点的键，应先检查真实记录结构。\n"
            "- cpu → data.summary.cpuPercent：cpumem_collector 读取 /proc/<pid>/stat 的 utime/stime，"
            "以及 /proc/stat 首行总 CPU jiffies；单进程值为 100*Δ(utime+stime)/Δ总jiffies*在线核数，"
            "summary 为作业内本次采到的进程之和。单位为单核百分比，100 表示约占满一核，可超过 100；"
            "不是申请核数的利用率。首帧无前一采样基线，不能视为正常区间利用率。\n"
            "- mem → data.summary.mem_rss_kb：同一采集器读取 /proc/<pid>/status 的 VmRSS 并求和，"
            "是采样时刻 RSS 快照，单位 KiB（乘 1024 才是 bytes），不是内存申请量或累计用量；"
            "进程共享页可能重复计数。cpu/mem 两个 summary 路径要求启用 summary 配置；"
            "缺失时检查 process_data 和配置，不填零。\n"
            "- io_bytes → data.job_total.rchar：NewIOUsageCollector 的 eBPF sys_exit_read/pread64 "
            "将返回值>0的字节按 job_id 累加，单位 bytes，自内核作业计数建立以来累计；"
            "仅覆盖已挂钩调用，不代表作业完整生命周期或所有 I/O API。它包括缓存命中、管道/socket 等，"
            "不是物理磁盘读字节，更不是 bytes/s 或读写总量。wchar 对应 write/pwrite64；"
            "rchar_speed/wchar_speed 为相邻采样累计值差除以实际秒数，单位 bytes/s；"
            "重启/计数回退需重建基线，不能产生负吞吐或跨重置相减。\n"
            "- metadata_ops → data.job_metadata_ops_rate：FSMetadataCollector 读取 eBPF 的 "
            "{job_id,op} calls 计数，按实际采集间隔差分后对 op 求和，单位 ops/s；"
            "是区间平均速率，不是累计次数。首次无基线或计数回退时速率为 0；"
            "job_metadata_ops_total 才是累计 calls，包含失败调用。覆盖 open、close、getattr、readdir、"
            "create、mkdir、mknod、unlink、rmdir、rename、link、symlink、readlink、setattr、"
            "getxattr、setxattr、listxattr、removexattr、statfs、sync、fsync 的已挂钩 syscall，"
            "不能理解为覆盖所有元数据调用（如 statx/openat2 未覆盖）。\n"
            "- net → 网络连接级统计（net_collector）：数据源是 /proc/<pid>/fd 的 socket inode 与 "
            "/proc/<pid>/net/{tcp,tcp6,udp,udp6}（进程所在网络命名空间的 socket 表，"
            "再按该进程的 fd inode 过滤），TCP 连接另经 netlink SOCK_DIAG 读取内核 tcp_info；"
            "不使用 eBPF，也没有网卡级收发字节。输出为 data.process_data[].connections[] 连接数组；"
            "job 级仅有 data.summary.connections[0] 合成汇总，且要求启用 summary 配置，"
            "否则可视化图表无 net 数据。连接字段：sent/recv 为该 TCP socket 的累计发送/接收字节"
            "（tcpi_bytes_sent/received）；send_rate/recv_rate 为相邻采样差分速率（bytes/s）；"
            "delivery_rate 为内核估算交付速率（bytes/s，非差分）；recv_q/send_q 为采样时刻"
            "收/发队列积压字节（瞬时值）；retrans 为累计重传次数；rto/rtt/rtt_var 单位微秒；"
            "state 为枚举整数（1=ESTABLISHED、7=CLOSE 等，不是内核十六进制），"
            "LISTEN/CLOSE/TIME_WAIT 条目已被丢弃；uid 是 socket 属主 uid，不是作业用户；"
            "端口为主机字节序。仅 TCP 有字节与速率：UDP 条目只有地址/端口/inode 等元数据，"
            "其 sent/recv/delivery_rate 在源码中未初始化，不保证为 0，应视为无效值。"
            "summary 合成连接只累加 sent/recv/send_rate/recv_rate/delivery_rate/retrans 六项，"
            "其余字段是设计默认值而非未初始化：uid=0xFFFFFFFF（-1）、state=0（UNKNOWN）、"
            "inode/fd/rto/rtt/rtt_var 为 0、地址为空，属预期占位，不是错误也不代表真实 socket 属性。"
            "识别汇总记录以 pid==0 为准：parser 将其输出到 data.summary 而非 data.process_data[]，"
            "连接本身不带 pid，应取父对象的 pid；不要用 uid==0xFFFFFFFF 或 state==0 判定无效——"
            "下游（TAP/展示侧）若按 uid==0xFFFFFFFF 过滤无效连接，必须放行 summary 记录，"
            "否则汇总连接会被误判丢弃。首帧速率因基线为空是接近 0 的极小值。"
            "net 无包计数、错误/丢包计数、网卡字节数或接口名；TAP 层也没有 net 字段别名"
            "（指标名固定为 net）。\n"
            "相关字段：cpumem 的 mem_vm_kb=VmSize、mem_peak_rss_kb=VmHWM（KiB），"
            "numThreads=Threads，memoryPercent=100*RSS/节点 MemTotal，不是申请内存利用率；"
            "当前源码未解析 VmSwap，mem_swap_kb 的 0 不能证明无交换。utime/stime 为 jiffies，"
            "hz 为每秒 jiffies；PID/PPID/name 是进程标识，不能将 summary 的 pid=0 当真实进程。\n"
            "new_io 的 syscr/syscw 是返回值>0的读/写调用累计次数（失败和 EOF 不计）；"
            "read_mean/write_mean 是每次调用字节均值，read_variance/write_variance 存 Welford M2，"
            "不是已归一化方差。元数据 job_ops 的 calls/success/errors 为累计次数，"
            "calls_rate/error_rate 为次数每秒（后者不是错误百分比），last_errno 为最近错误码；"
            "total_latency_ns/max_latency_ns 为纳秒时延统计，不是作业运行时长。\n"
            "不要把 job_total/summary 与 processes/files 明细重复相加；明细关闭或进程退出、"
            "FD 无法反查时 files/processes 可能为空，不能据此断言无 I/O。"
            "同一作业不同节点要先区分主机、采集器和时间窗再聚合；CPU/RSS 快照不沿时间累加，"
            "累计计数也不能逐帧相加，跨采集器的同类指标不能相加。\n"
            "源码依据（JobLens 仓库）：src/collector/cpumem_collector.cpp（CPUOf/MemOf/collect），"
            "src/collector/new_io_usage_collector.cpp、src/ebpf/job_io_new.bpf.c，"
            "src/collector/fs_metadata_collector.cpp、src/ebpf/fs_metadata.bpf.c，"
            "src/collector/net_usage_collector.cpp（/proc/net 与 netlink 解析、summary 聚合），"
            "src/writer/es_writer.cpp。旧 io_collector 使用 /proc/<pid>/io，输出 summary.rchar "
            "而非 job_total.rchar；不能套用新结构。缺失或未知字段须查对应版本的 parser/文档，"
            "不能仅凭字段名推断来源、单位或把缺失当成零。"
        ),
        "api_usage": (
            "默认逐行读取 NDJSON：GET /api/v2/share/<token>/stream；原始科学数据不采样。"
            "只有完整 EOF 与 done.complete=true 且 truncated=false 才完整；错误、取消不推进覆盖。"
            "旧 JSON 兼容：curl -X GET 'https://<public-host>/api/v2/share/<token>'。"
            "触发采集：curl -X POST 'https://<public-host>/api/v2/agent/<token>/collect' "
            "-H 'Content-Type: application/json' -d '{\"cluster_name\":\"ihep_condor\","
            "\"job_id\":\"123.0\"}'。"
            "创建分享：curl -X POST 'https://<public-host>/api/v2/agent/<token>/share' "
            "-H 'Content-Type: application/json' -d '{\"cluster_name\":\"ihep_condor\","
            "\"job_id\":\"123.0\"}'。"
        ),
        "polling": (
            "触发后每10s查询 /api/v2/share/<token>/availability，最多5分钟；exists=true 后读取窄时间窗 stream_url。"
        ),
    },
    "en": {
        "intro": (
            "JobLens is a monitoring and sharing service for HTC/HPC jobs. It helps inspect job-level "
            "CPU, memory, I/O, metadata-operation, and network-connection metrics. The data comes "
            "from node-side /proc and eBPF collection, making it useful for diagnosing high-throughput "
            "and cluster job resource behavior."
        ),
        "fields": FIELD_ALIASES,
        "collection": (
            "Alias paths address each collector record, not the response data.records container; "
            "TAP may flatten them into dotted keys. cpu=data.summary.cpuPercent: cpumem reads "
            "/proc/<pid>/stat and /proc/stat; 100*delta(utime+stime)/delta(total jiffies)*online cores, "
            "summed over sampled job processes. 100 means one busy core, not the whole machine or "
            "allocated CPUs; discard the first unbaselined CPU sample. "
            "mem=data.summary.mem_rss_kb: summed VmRSS snapshots from /proc/<pid>/status in KiB "
            "(multiply by 1024 for bytes); shared pages can be double-counted. Both aliases require "
            "cpumem summary enabled. VmSize/VmHWM supply mem_vm_kb/mem_peak_rss_kb; "
            "memoryPercent uses node MemTotal, not the requested memory. VmSwap is not parsed "
            "in the referenced source, so mem_swap_kb=0 does not prove absence of swapping. "
            "io_bytes=data.job_total.rchar: new_io eBPF adds positive read/pread64 return bytes "
            "by job_id, cumulative since tracking began, including cache, pipes and sockets. "
            "Not physical disk traffic, all I/O APIs, read+write bytes, or bytes/s. wchar covers "
            "write/pwrite64; *_speed is counter delta divided by elapsed seconds. Rebaseline on "
            "resets. syscr/syscw count positive-return calls; *_mean is bytes/call and *_variance "
            "stores Welford M2, not normalized variance. "
            "metadata_ops=data.job_metadata_ops_rate: fs_metadata sums per-operation eBPF call "
            "counter deltas divided by actual sample seconds (ops/s); first/reset samples yield zero. "
            "job_metadata_ops_total is cumulative calls, including failures. Only hooked syscalls "
            "are covered, not statx/openat2 or all filesystem operations. job_ops calls/success/errors "
            "are counts, calls_rate/error_rate are counts/s, not percentages; latency fields ending "
            "in _ns are nanoseconds. Do not sum snapshots/cumulative counters over time or combine "
            "job totals with process/file details. Separate hosts, collectors and time windows first. "
            "Empty details may reflect disabled detail collection or vanished processes/FDs; "
            "missing fields are not zeros. "
            "net fields → connection-level statistics (net_collector): sourced from /proc/<pid>/fd "
            "socket inodes plus /proc/<pid>/net/{tcp,tcp6,udp,udp6} (the process network namespace "
            "socket table filtered by that process's fd inodes); TCP connections additionally read "
            "kernel tcp_info over netlink SOCK_DIAG; no eBPF and no NIC-level counters. Output is "
            "data.process_data[].connections[]; the only job-level value is the synthetic "
            "data.summary.connections[0], which requires the summary option enabled or charts stay "
            "empty. Per connection: sent/recv are cumulative bytes for that TCP socket "
            "(tcpi_bytes_sent/received); send_rate/recv_rate are inter-sample delta rates (bytes/s); "
            "delivery_rate is a kernel delivery-rate estimate (bytes/s, not a delta); recv_q/send_q "
            "are instantaneous queue backlogs in bytes; retrans is a cumulative retransmit count; "
            "rto/rtt/rtt_var are microseconds; state is an enum integer (1=ESTABLISHED, 7=CLOSE, "
            "not kernel hex) with LISTEN/CLOSE/TIME_WAIT dropped; uid is the socket owner uid, not "
            "the job user; ports are host byte order. Only TCP has byte counts and rates: UDP "
            "entries carry metadata only, and their sent/recv/delivery_rate are uninitialized in "
            "source - not guaranteed zero, treat as invalid. The summary connection sums only "
            "sent/recv/send_rate/recv_rate/delivery_rate/retrans; every other field is a "
            "deliberate default, not uninitialized garbage: uid=0xFFFFFFFF (-1), state=0 "
            "(UNKNOWN), zero inode/fd/rto/rtt/rtt_var, and empty addresses are expected "
            "placeholders, not errors or real socket attributes. Identify summary records by "
            "pid==0 (the parser emits them into data.summary instead of data.process_data[]; "
            "connections carry no pid of their own - use the parent object's pid), never by "
            "uid==0xFFFFFFFF or state==0: downstream filters (TAP/visualization) that drop "
            "connections on uid==0xFFFFFFFF must exempt summary records, or the aggregate "
            "connection will be wrongly discarded. First-sample rates are tiny near-zero "
            "values from empty baselines. Net has no packet "
            "counts, error/drop counters, NIC byte totals, or interface names, and TAP exposes no "
            "net field alias (the metric name is just net). Legacy io_collector reads "
            "/proc/<pid>/io and exposes summary.rchar, not job_total.rchar. "
            "Source: JobLens src/collector/cpumem_collector.cpp, "
            "new_io_usage_collector.cpp, fs_metadata_collector.cpp, net_usage_collector.cpp; "
            "src/ebpf/job_io_new.bpf.c, "
            "fs_metadata.bpf.c; src/writer/es_writer.cpp. Consult deployed-version parsers for "
            "additional fields; never infer units or collection methods from names alone."
        ),
        "api_usage": (
            "Prefer line-by-line NDJSON from /api/v2/share/<token>/stream; raw precision is preserved. Require EOF and complete non-truncated done. Legacy JSON: curl -X GET 'https://<public-host>/api/v2/share/<token>'. "
            "Trigger collection: curl -X POST 'https://<public-host>/api/v2/agent/<token>/collect' "
            "-H 'Content-Type: application/json' -d '{\"cluster_name\":\"ihep_condor\","
            "\"job_id\":\"123.0\"}'. "
            "Create a share link: curl -X POST 'https://<public-host>/api/v2/agent/<token>/share' "
            "-H 'Content-Type: application/json' -d '{\"cluster_name\":\"ihep_condor\","
            "\"job_id\":\"123.0\"}'."
        ),
        "polling": (
            "After collection is triggered, ES ingestion and TAP query visibility can take a short time. "
            "Poll /api/v2/share/<token>/availability every 10s for up to 5 minutes; once exists, read stream_url with a narrow window."
        ),
    },
    "endpoints": [
        {"method": "GET", "path": "/api/v2/share/{token}/stream", "params": ["token", "from", "to", "collector", "fields", "max_records", "cursor"]},
        {"method": "GET", "path": "/api/v2/share/{token}/availability", "params": ["token"]},
        {"method": "GET", "path": "/api/v2/share/{token}", "params": ["token"]},
        {"method": "POST", "path": "/api/v2/agent/{token}/collect", "params": ["token"]},
        {"method": "POST", "path": "/api/v2/agent/{token}/share", "params": ["token"]},
        {"method": "GET", "path": "/api/v2/docs/data-intro", "params": []},
        {"method": "GET", "path": "/api/v2/docs/data-intro/version", "params": []},
    ],
}


def intro_version(payload: DataIntro) -> str:
    """计算释义文档内容版本：规范 JSON 的 SHA-256 前 16 位十六进制。

    版本只随文档内容变化，与进程重启、时间无关——Agent 缓存版本号即可判断
    本地文档是否过期（见 /api/v2/docs/data-intro/version 端点）。
    """
    canonical = json.dumps(payload, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()[:16]


DATA_INTRO_VERSION: Final[str] = intro_version(DATA_INTRO)
