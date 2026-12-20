package graw

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSH 密钥管理（数据文件与 Python 版一致：data/sshkeys.json + data/sshkeys/<id>/{id,pub}）。

var (
	sshKeyMu     sync.Mutex
	sshKeyIDRe   = regexp.MustCompile(`^key_[0-9a-fA-F]{6,32}$`)
	sshKeyTypeRe = regexp.MustCompile(`^(ed25519|rsa|ecdsa|ml-dsa-(?:44|65|87)(?:-ed25519)?)$`)
	sshKeyMaxPEM = 64 * 1024
	// 公钥行 = 算法 + base64 公钥 + 可选注释（注释可为中文/符号，但不能含控制字符）。
	// 支持经典算法与抗量子算法（纯 ML-DSA、ML-DSA + Ed25519 复合）。
	sshPubLineRe = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(?:256|384|521)|ssh-mldsa-?(?:44|65|87)(?:-ed25519)?(?:@openssh\.com)?)\s+[A-Za-z0-9+/=]+(?:\s+[^\x00-\x1f\x7f]*)?$`)
)

// supportedSSHKeyTypes 列出支持的密钥算法（前端下拉与接口说明共用同一套名称）。
var supportedSSHKeyTypes = []string{
	sshKeyTypeMLDSA44Ed25519,
	sshKeyTypeMLDSA44,
	sshKeyTypeMLDSA65,
	sshKeyTypeMLDSA87,
	sshKeyTypeMLDSA65Ed25519,
	sshKeyTypeMLDSA87Ed25519,
	"ed25519",
	"rsa",
	"ecdsa",
}

func sshKeysMetaPath() string { return DataPath("sshkeys.json") }
func sshKeysDir() string      { return DataPath("sshkeys") }

func loadSSHKeyMeta() map[string]any {
	sshKeyMu.Lock()
	defer sshKeyMu.Unlock()
	data := map[string]any{"version": 1, "keys": []any{}}
	if err := ReadJSON(sshKeysMetaPath(), &data); err != nil || data == nil {
		return map[string]any{"version": 1, "keys": []any{}}
	}
	if _, ok := data["keys"]; !ok {
		data["keys"] = []any{}
	}
	return data
}

func saveSSHKeyMeta(data map[string]any) error {
	sshKeyMu.Lock()
	defer sshKeyMu.Unlock()
	return WriteJSONFile(sshKeysMetaPath(), data)
}

func sshKeyList(data map[string]any) []map[string]any {
	out := []map[string]any{}
	if arr, ok := data["keys"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func sshFingerprint(pubLine string) string {
	parts := strings.Fields(pubLine)
	if len(parts) < 2 {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func sshKeyTypeOf(key ssh.PublicKey) string {
	switch key.Type() {
	case "ssh-ed25519":
		return "ed25519"
	case "ssh-rsa":
		return "rsa"
	case sshAlgoMLDSA44:
		return sshKeyTypeMLDSA44
	case sshAlgoMLDSA65:
		return sshKeyTypeMLDSA65
	case sshAlgoMLDSA87:
		return sshKeyTypeMLDSA87
	case sshAlgoMLDSA44Ed25519:
		return sshKeyTypeMLDSA44Ed25519
	case sshAlgoMLDSA65Ed25519:
		return sshKeyTypeMLDSA65Ed25519
	case sshAlgoMLDSA87Ed25519:
		return sshKeyTypeMLDSA87Ed25519
	default:
		if strings.HasPrefix(key.Type(), "ecdsa-") {
			return "ecdsa"
		}
	}
	return "unknown"
}

func sshPrivateDir(keyID string) string { return filepath.Join(sshKeysDir(), keyID) }

// sshKeyPair 封装一次生成/导入得到的密钥材料与签名器。
type sshKeyPair struct {
	keyType string
	rawKey  any        // 标准算法私钥（传给 ssh.MarshalPrivateKey）；PQ 密钥为 nil，由 signer 自带序列化
	signer  ssh.Signer // 统一用于导出公钥与 SSH 认证
}

func generateSSHKeyPair(keyType string) (*sshKeyPair, error) {
	if isPQSSHKeyType(keyType) {
		signer, err := generatePQSSHSigner(keyType)
		if err != nil {
			return nil, err
		}
		return &sshKeyPair{keyType: keyType, signer: signer}, nil
	}
	var rawKey any
	var err error
	switch keyType {
	case "rsa":
		rawKey, err = rsa.GenerateKey(rand.Reader, 3072)
	case "ecdsa":
		rawKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	default:
		_, rawKey, err = ed25519.GenerateKey(rand.Reader)
	}
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(rawKey)
	if err != nil {
		return nil, err
	}
	return &sshKeyPair{keyType: sshKeyTypeOf(signer.PublicKey()), rawKey: rawKey, signer: signer}, nil
}

func writeSSHKeyFiles(keyID string, pair *sshKeyPair, pubLine string) error {
	var privPEM []byte
	if pqSigner, ok := pair.signer.(*pqSSHSigner); ok {
		raw, err := marshalPQPrivateKey(pqSigner)
		if err != nil {
			return err
		}
		privPEM = raw
	} else {
		block, err := ssh.MarshalPrivateKey(pair.rawKey, "")
		if err != nil {
			return err
		}
		privPEM = pem.EncodeToMemory(block)
	}
	dir := sshPrivateDir(keyID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	privPath := filepath.Join(dir, "id")
	if err := os.WriteFile(privPath, privPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "pub"), []byte(pubLine+"\n"), 0o600)
}

func readSSHPub(keyID string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(sshPrivateDir(keyID), "pub"))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

// sshKeyMetaPublic 补齐展示/提示字段（是否抗量子、经典算法安全警告）。
func sshKeyMetaPublic(k map[string]any) map[string]any {
	keyType := str(k["key_type"])
	out := map[string]any{
		"id": k["id"], "name": k["name"], "key_type": keyType,
		"comment": k["comment"], "fingerprint": k["fingerprint"],
		"created_at":        k["created_at"],
		"quantum_resistant": isPQSSHKeyType(keyType),
	}
	if isLegacySSHKeyType(keyType) {
		out["security_warning"] = legacySSHKeyWarning
	}
	return out
}

func registerSSHKeyRoutes(a *App) {
	a.Get("/api/sshkeys", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		data := loadSSHKeyMeta()
		keys := []map[string]any{}
		for _, k := range sshKeyList(data) {
			keys = append(keys, sshKeyMetaPublic(k))
		}
		return WriteJSON(w, 200, map[string]any{
			"keys":                keys,
			"supported_key_types": supportedSSHKeyTypes,
			"pq_key_exchanges":    sshPQKeyExchangeAlgos,
			"legacy_key_warning":  legacySSHKeyWarning,
		})
	})
	a.Get("/api/sshkeys/nodes", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		store := loadNodeStore()
		nodes := []map[string]any{}
		for id, node := range store.Nodes {
			nodes = append(nodes, publicNode(id, node))
		}
		return WriteJSON(w, 200, map[string]any{"nodes": nodes})
	})
	a.Post("/api/sshkeys", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Name    string `json:"name"`
			KeyType string `json:"key_type"`
			Comment string `json:"comment"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		name := strings.TrimSpace(req.Name)
		if name == "" || len(name) > 64 {
			return NewHTTPError(400, "密钥名称不能为空且不超过 64 字符")
		}
		keyType := normalizeSSHKeyType(req.KeyType)
		if !sshKeyTypeRe.MatchString(keyType) {
			return NewHTTPError(422, "密钥类型仅支持 ed25519 / rsa / ecdsa / ml-dsa-44-ed25519 / ml-dsa-44 / ml-dsa-65 / ml-dsa-87")
		}
		comment := strings.TrimSpace(req.Comment)
		if comment == "" {
			comment = "graw-" + name
		}
		if len(comment) > 128 {
			return NewHTTPError(400, "注释过长")
		}
		if strings.ContainsAny(comment, "\r\n\x00") {
			return NewHTTPError(400, "注释不能包含换行或控制字符")
		}
		pair, err := generateSSHKeyPair(keyType)
		if err != nil {
			return NewHTTPError(500, "密钥生成失败")
		}
		pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pair.signer.PublicKey()))) + " " + comment
		keyID := "key_" + randomHex(10)
		if err := writeSSHKeyFiles(keyID, pair, pubLine); err != nil {
			return NewHTTPError(500, "密钥文件写入失败")
		}
		meta := map[string]any{
			"id": keyID, "name": name, "key_type": pair.keyType,
			"comment": comment, "fingerprint": sshFingerprint(pubLine),
			"created_at":        time.Now().Format("2006-01-02T15:04:05"),
			"quantum_resistant": isPQSSHKeyType(pair.keyType),
		}
		if isLegacySSHKeyType(pair.keyType) {
			meta["security_warning"] = legacySSHKeyWarning
		}
		data := loadSSHKeyMeta()
		data["keys"] = append(sshKeyList(data), meta)
		if err := saveSSHKeyMeta(data); err != nil {
			return err
		}
		return WriteJSON(w, 200, meta)
	})
	a.Post("/api/sshkeys/import", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Name       string `json:"name"`
			PrivateKey string `json:"private_key"`
			Passphrase string `json:"passphrase"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		name := strings.TrimSpace(req.Name)
		pemText := strings.TrimSpace(req.PrivateKey)
		if name == "" || len(name) > 64 || pemText == "" || len(pemText) > sshKeyMaxPEM {
			return NewHTTPError(400, "名称或私钥长度非法")
		}
		var pair *sshKeyPair
		var rawKey any
		var err error
		if req.Passphrase != "" {
			rawKey, err = ssh.ParseRawPrivateKeyWithPassphrase([]byte(pemText), []byte(req.Passphrase))
		} else {
			rawKey, err = ssh.ParseRawPrivateKey([]byte(pemText))
		}
		if err != nil {
			// 标准 SSH 私钥解析失败时，再尝试面板自定义的抗量子私钥 PEM。
			if pqSigner, pqErr := parsePQPrivateKey([]byte(pemText), req.Passphrase); pqErr == nil {
				pair = &sshKeyPair{keyType: pqSigner.store.KeyType, signer: pqSigner}
			} else {
				return NewHTTPError(400, "私钥解析失败: "+err.Error())
			}
		} else {
			signer, serr := ssh.NewSignerFromKey(rawKey)
			if serr != nil {
				return NewHTTPError(400, "私钥解析失败")
			}
			pair = &sshKeyPair{keyType: sshKeyTypeOf(signer.PublicKey()), rawKey: rawKey, signer: signer}
		}
		pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pair.signer.PublicKey())))
		keyID := "key_" + randomHex(10)
		if err := writeSSHKeyFiles(keyID, pair, pubLine); err != nil {
			return NewHTTPError(500, "密钥文件写入失败")
		}
		meta := map[string]any{
			"id": keyID, "name": name, "key_type": pair.keyType,
			"comment": "", "fingerprint": sshFingerprint(pubLine),
			"created_at":        time.Now().Format("2006-01-02T15:04:05"),
			"quantum_resistant": isPQSSHKeyType(pair.keyType),
		}
		if isLegacySSHKeyType(pair.keyType) {
			meta["security_warning"] = legacySSHKeyWarning
		}
		data := loadSSHKeyMeta()
		data["keys"] = append(sshKeyList(data), meta)
		if err := saveSSHKeyMeta(data); err != nil {
			return err
		}
		return WriteJSON(w, 200, meta)
	})
	a.Get("/api/sshkeys/{key_id}/public", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		keyID := PathParam(r, "key_id")
		if !sshKeyIDRe.MatchString(keyID) {
			return NewHTTPError(400, "非法密钥 ID")
		}
		pub, ok := readSSHPub(keyID)
		if !ok || !sshPubLineRe.MatchString(pub) {
			return NewHTTPError(404, "公钥文件缺失")
		}
		return WriteJSON(w, 200, map[string]any{
			"id": keyID, "public_key": pub, "fingerprint": sshFingerprint(pub),
		})
	})
	a.Post("/api/sshkeys/{key_id}/deploy", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		keyID := PathParam(r, "key_id")
		if !sshKeyIDRe.MatchString(keyID) {
			return NewHTTPError(400, "非法密钥 ID")
		}
		var req struct {
			NodeID string `json:"node_id"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		pub, ok := readSSHPub(keyID)
		if !ok || !sshPubLineRe.MatchString(pub) {
			return NewHTTPError(500, "公钥内容异常")
		}
		node := loadNodeStore().Nodes[req.NodeID]
		nodeType := ""
		if node != nil {
			nodeType = str(node["type"])
		}
		// 前端节点列表包含本机与 SSH 节点：本机通过 HostShell 部署，
		// SSH 节点先做连通性测试，避免部署到不可达节点静默失败。
		if node == nil || (nodeType != "ssh" && nodeType != "local") {
			return NewHTTPError(400, "目标节点不存在或类型不支持")
		}
		if nodeType == "ssh" {
			if _, err := sshConnect(node, 10*time.Second); err != nil {
				return NewHTTPError(400, "目标节点不可达："+err.Error())
			}
		}
		cmd := "mkdir -p ~/.ssh && chmod 700 ~/.ssh && " +
			"grep -qxF " + shellQuote(pub) + " ~/.ssh/authorized_keys 2>/dev/null || " +
			"printf '%s\\n' " + shellQuote(pub) + " >> ~/.ssh/authorized_keys; " +
			"chmod 600 ~/.ssh/authorized_keys"
		_, stderr, code, err := runShellOnNode(req.NodeID, cmd, 30*time.Second)
		if err != nil || code != 0 {
			return NewHTTPError(500, "部署失败："+truncateStr(strings.TrimSpace(stderr), 200))
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "node_id": req.NodeID,
			"node_name":   defaultString(str(node["name"]), req.NodeID),
			"fingerprint": sshFingerprint(pub),
		})
	})
	a.Delete("/api/sshkeys/{key_id}", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		keyID := PathParam(r, "key_id")
		if !sshKeyIDRe.MatchString(keyID) {
			return NewHTTPError(400, "非法密钥 ID")
		}
		data := loadSSHKeyMeta()
		keys := sshKeyList(data)
		kept := []map[string]any{}
		found := false
		for _, k := range keys {
			if str(k["id"]) == keyID {
				found = true
			} else {
				kept = append(kept, k)
			}
		}
		if !found {
			return NewHTTPError(404, "密钥不存在")
		}
		data["keys"] = kept
		if err := saveSSHKeyMeta(data); err != nil {
			return err
		}
		_ = os.RemoveAll(sshPrivateDir(keyID))
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
}

// sshKeyForNode 用于节点密钥登录时定位面板保管的私钥（兼容 Python 目录结构）。
func sshKeyForNode(node map[string]any) (string, bool) {
	keyPath := strings.TrimSpace(str(node["key_path"]))
	if keyPath == "" {
		return "", false
	}
	if Exists(keyPath) {
		return keyPath, true
	}
	if Exists(HostPath(keyPath)) {
		return HostPath(keyPath), true
	}
	return "", false
}
