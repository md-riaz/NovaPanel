package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"novapanel/internal/agent"
	"novapanel/internal/rpc"
	_ "novapanel/internal/verbs"
	"os"
	"path/filepath"
	"testing"
)

func TestCtlPing(t *testing.T) {
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s := rpc.NewServer(agent.New())
	s.WebUID = uint32(os.Geteuid())
	go func() { _ = s.Serve(l) }()
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-socket", l.Addr().String(), "ping"}, &out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"version"`)) {
		t.Fatalf("output %s", out.String())
	}
	if err := run(context.Background(), nil, io.Discard); err == nil {
		t.Fatal("missing verb accepted")
	}
}

func TestCtlBackupConfigAlias(t *testing.T) {
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s := rpc.NewServer(agent.New())
	s.WebUID = uint32(os.Geteuid())
	s.Registry = map[string]rpc.Verb{"panel.backup_config": {Name: "panel.backup_config", Public: true, NewArgs: func() any { return &struct{}{} }, Run: func(context.Context, *agent.Agent, any) (any, error) {
		return map[string]string{"verb": "panel.backup_config"}, nil
	}}}
	go func() { _ = s.Serve(l) }()
	var out bytes.Buffer
	if err = run(context.Background(), []string{"-socket", l.Addr().String(), "backup-config", "repo-123"}, &out); err != nil {
		t.Fatal(err)
	}
	var reply rpc.Reply
	if err = json.Unmarshal(out.Bytes(), &reply); err != nil || !reply.OK {
		t.Fatalf("reply=%s err=%v", out.String(), err)
	}
}
