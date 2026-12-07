package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/125487684/box4chat/llm"
)

// TestDiceRange 执行结果必须是 1-6 且可解析为 JSON
func TestDiceRange(t *testing.T) {
	d := Dice{}
	for i := 0; i < 20; i++ {
		out, err := d.Execute(llm.ToolCall{})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		var res struct {
			Result int `json:"result"`
		}
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("output not valid json: %s", out)
		}
		if res.Result < 1 || res.Result > 6 {
			t.Errorf("result = %d, want 1-6", res.Result)
		}
	}
}

// TestDiceDecl 声明的名称与描述非空、参数是合法 JSON
func TestDiceDecl(t *testing.T) {
	decl := Dice{}.Decl()
	if decl.Name != "roll_dice" || decl.Description == "" {
		t.Errorf("decl = %+v, want name roll_dice with description", decl)
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(decl.Parameters), &schema); err != nil {
		t.Errorf("parameters not valid json: %v", err)
	}
}

// TestRegistryUnknownTool 未注册的工具名必须报错而非 panic
func TestRegistryUnknownTool(t *testing.T) {
	r := NewRegistry()
	r.Register(Dice{})

	// workspace 传假值即可：unknown tool 在查名阶段就返回，不会碰盘
	_, err := r.Execute("ws", llm.ToolCall{Name: "web_search"})
	if err == nil {
		t.Fatal("unknown tool should error")
	}
	if !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("err = %v, want mention unknown tool", err)
	}
}

// TestRegistryDecls 注册后 Decls 应包含对应声明
func TestRegistryDecls(t *testing.T) {
	r := NewRegistry()
	r.Register(Dice{})

	decls := r.Decls()
	if len(decls) != 1 || decls[0].Name != "roll_dice" {
		t.Errorf("decls = %+v, want 1 roll_dice", decls)
	}
}
