package graw

import (
	"net/http"
	"strings"
	"time"
)

// 备忘录内容上限（256KB），防止无限写入撑爆 data 分区。
const maxNoteBytes = 256 * 1024

// 待办列表限制：条数与单条文本/备注长度都做上限校验，避免单次请求或数据文件无限膨胀。
const (
	maxTodoItems     = 300
	maxTodoTextBytes = 2000
	maxTodoNoteBytes = 4000
)

type noteData struct {
	Content string `json:"content"`
}

// 待办事项（/api/todos）：桌面卡片「待办」标签页的持久化数据，存 data/todos.json。
// 读写采用整表覆盖（客户端每次提交完整列表），字段含义：
//   - id：客户端生成的稳定标识（缺失/重复时由服务端补发）；
//   - text：待办内容（必填，已划掉的也保留原文）；
//   - note：备注（可空）；
//   - done：是否已划掉。
type todoItem struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Note string `json:"note"`
	Done bool   `json:"done"`
}

type todoData struct {
	Items []todoItem `json:"items"`
}

// todoNewID 生成服务端兜底待办 id（客户端未提供或重复时使用）。
// 用纳秒时间戳 + 序号即可：id 只用于前端列表 key / 操作定位，不承担安全凭证作用。
func todoNewID(seen map[string]bool, seq int) string {
	for {
		cand := "t" + itoa(int(time.Now().UnixNano())) + "-" + itoa(seq)
		if !seen[cand] {
			return cand
		}
		seq++
	}
}

func registerNotesRoutes(a *App) {
	a.Get("/api/notes", protected(), func(w http.ResponseWriter, r *http.Request) error {
		var data noteData
		if err := ReadJSON(DataPath("notes.json"), &data); err != nil && !IsNotExist(err) {
			data = noteData{Content: ""}
		}
		return WriteJSON(w, 200, data)
	})
	a.Post("/api/notes", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		u := CurrentUser(r)
		var req noteData
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if len([]byte(req.Content)) > maxNoteBytes {
			return NewHTTPError(413, "备忘录内容过大（最大 256KB），请精简后保存")
		}
		if err := WriteJSONFile(DataPath("notes.json"), noteData{Content: req.Content}); err != nil {
			return err
		}
		AuditRecord("更新备忘录", u.Username(), ClientIP(r), "")
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})

	// 待办事项：读与备忘录一致（登录且已改默认密码即可），写要求完整管理员。
	a.Get("/api/todos", protected(), func(w http.ResponseWriter, r *http.Request) error {
		var data todoData
		if err := ReadJSON(DataPath("todos.json"), &data); err != nil && !IsNotExist(err) {
			data = todoData{}
		}
		if data.Items == nil {
			data.Items = []todoItem{} // 空列表也输出 []，避免前端拿到 null
		}
		return WriteJSON(w, 200, data)
	})
	a.Post("/api/todos", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		u := CurrentUser(r)
		var req todoData
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if len(req.Items) > maxTodoItems {
			return NewHTTPError(400, "待办数量过多（最多 300 条）")
		}
		items := make([]todoItem, 0, len(req.Items))
		seen := make(map[string]bool, len(req.Items))
		for _, it := range req.Items {
			text := strings.TrimSpace(it.Text)
			if text == "" {
				continue // 空文本条目不落盘，避免界面出现空白待办
			}
			if len([]byte(text)) > maxTodoTextBytes {
				return NewHTTPError(400, "单条待办内容过长（最大 2KB）")
			}
			note := strings.TrimSpace(it.Note)
			if len([]byte(note)) > maxTodoNoteBytes {
				return NewHTTPError(400, "单条待办备注过长（最大 4KB）")
			}
			id := strings.TrimSpace(it.ID)
			if len(id) > 64 {
				id = ""
			}
			if id == "" || seen[id] {
				id = todoNewID(seen, len(items))
			}
			seen[id] = true
			items = append(items, todoItem{ID: id, Text: text, Note: note, Done: it.Done})
		}
		if err := WriteJSONFile(DataPath("todos.json"), todoData{Items: items}); err != nil {
			return err
		}
		AuditRecord("更新待办", u.Username(), ClientIP(r), "")
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
}
