package graw

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeDockerMonitorKeywords(t *testing.T) {
	got, err := normalizeDockerMonitorKeywords([]string{"  OOM  ", "oom", "", "bad\x00key", "Connection refused"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("期望 3 个关键字，实际 %d: %v", len(got), got)
	}
	if got[0] != "OOM" || got[1] != "badkey" || got[2] != "Connection refused" {
		t.Fatalf("关键字清洗结果不符: %v", got)
	}
	if _, err := normalizeDockerMonitorKeywords([]string{strings.Repeat("a", 101)}); err == nil {
		t.Fatalf("超长关键字应被拒绝")
	}
	many := make([]string, 0, 60)
	for i := 0; i < 60; i++ {
		many = append(many, "kw"+itoa(i))
	}
	if _, err := normalizeDockerMonitorKeywords(many); err == nil {
		t.Fatalf("超过数量上限的关键字应被拒绝")
	}
}

func TestNormalizeDockerMonitorNotifyKeywords(t *testing.T) {
	keywords := []string{"OutOfMemory", "支付失败", "Connection refused"}
	got := normalizeDockerMonitorNotifyKeywords(
		[]string{"outofmemory", "OUTOFMEMORY", "不存在", " 支付失败 "}, keywords)
	if len(got) != 2 || got[0] != "OutOfMemory" || got[1] != "支付失败" {
		t.Fatalf("锁定通知关键字归一化不符: %v", got)
	}
	if empty := normalizeDockerMonitorNotifyKeywords(nil, keywords); empty == nil || len(empty) != 0 {
		t.Fatalf("空输入应返回空切片: %#v", empty)
	}
}

func TestDockerMonitorNotifyLockedAndCooldown(t *testing.T) {
	cfg := dockerMonitorConfig{
		Enabled: true, CaptureErrors: true,
		Keywords:       []string{"OutOfMemory", "Connection refused"},
		NotifyKeywords: []string{"OutOfMemory"},
	}
	if !dockerMonitorNotifyLocked("outofmemory", cfg) {
		t.Fatalf("大小写不敏感应判定为锁定关键字")
	}
	if dockerMonitorNotifyLocked("Connection refused", cfg) {
		t.Fatalf("未锁定关键字不应判定为通知")
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	id, kw := "test-container-notify", "OutOfMemory"
	dockerMonitorNotifyMu.Lock()
	delete(dockerMonitorNotifyLast, id+"\x00"+strings.ToLower(kw))
	dockerMonitorNotifyMu.Unlock()
	if !dockerMonitorShouldNotify(id, kw, now) {
		t.Fatalf("首次命中应允许通知")
	}
	if dockerMonitorShouldNotify(id, kw, now.Add(10*time.Second)) {
		t.Fatalf("冷却期内不应重复通知")
	}
	if !dockerMonitorShouldNotify(id, kw, now.Add(61*time.Second)) {
		t.Fatalf("冷却期后应允许再次通知")
	}
	dockerMonitorNotifyMu.Lock()
	delete(dockerMonitorNotifyLast, id+"\x00"+strings.ToLower(kw))
	dockerMonitorNotifyMu.Unlock()
}

func TestDockerMonitorMatch(t *testing.T) {
	cfg := dockerMonitorConfig{Enabled: true, CaptureErrors: true, Keywords: []string{"OutOfMemory", "支付失败"}}
	if kind, kw := dockerMonitorMatch("2026-01-01 ERROR something failed", cfg); kind != "error" || kw != "" {
		t.Fatalf("疑似报错匹配不符: kind=%s kw=%s", kind, kw)
	}
	// 关键字优先于报错规则
	if kind, kw := dockerMonitorMatch("ERROR: OutOfMemory while starting", cfg); kind != "keyword" || kw != "OutOfMemory" {
		t.Fatalf("关键字匹配不符: kind=%s kw=%s", kind, kw)
	}
	// 大小写不敏感
	if kind, kw := dockerMonitorMatch("container says outofmemory", cfg); kind != "keyword" || kw != "OutOfMemory" {
		t.Fatalf("大小写不敏感匹配不符: kind=%s kw=%s", kind, kw)
	}
	cfg.CaptureErrors = false
	if kind, _ := dockerMonitorMatch("panic: boom", cfg); kind != "" {
		t.Fatalf("关闭疑似报错后不应命中: kind=%s", kind)
	}
	if kind, _ := dockerMonitorMatch("正常日志 all good", cfg); kind != "" {
		t.Fatalf("普通日志不应命中: kind=%s", kind)
	}
}

func TestDockerMonitorParseAndCursorDedupe(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	out := strings.Join([]string{
		"2026-01-02T03:04:04.100000000Z \x1b[31mERROR first failure\x1b[0m",
		"2026-01-02T03:04:05.200000000Z normal line",
	}, "\n")
	lines := dockerMonitorParseLogOutput(out, now)
	if len(lines) != 2 {
		t.Fatalf("解析行数不符: %d", len(lines))
	}
	if lines[0].Line != "ERROR first failure" {
		t.Fatalf("ANSI 未清理或时间排序不符: %q", lines[0].Line)
	}
	cfg := dockerMonitorConfig{Enabled: true, CaptureErrors: true, Keywords: []string{"normal"}, NotifyKeywords: []string{"normal"}}
	recs, cursor := dockerMonitorFilterLines(lines, dockerMonitorCursor{}, cfg, "abc", "web")
	if len(recs) != 2 {
		t.Fatalf("首次扫描应命中 2 条，实际 %d", len(recs))
	}
	if recs[0].Notify || !recs[1].Notify {
		t.Fatalf("锁定通知标记不符: %+v", recs)
	}
	// 相同日志再次出现（--since 边界重叠）：应全部跳过
	recs2, cursor2 := dockerMonitorFilterLines(lines, cursor, cfg, "abc", "web")
	if len(recs2) != 0 {
		t.Fatalf("重复扫描不应再产生记录，实际 %d", len(recs2))
	}
	// 追加一条新日志：只记录新增行
	more := dockerMonitorParseLogOutput("2026-01-02T03:04:06.000000000Z ERROR second failure", now)
	recs3, _ := dockerMonitorFilterLines(more, cursor2, cfg, "abc", "web")
	if len(recs3) != 1 || !strings.Contains(recs3[0].Line, "second failure") {
		t.Fatalf("增量扫描结果不符: %+v", recs3)
	}
}
