package graw

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa44"
	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cloudflare/circl/sign/mldsa/mldsa87"
	"golang.org/x/crypto/ssh"
)

// 抗量子 SSH 密钥支持。
//
// 说明：
//   - 纯 ML-DSA 公钥线格式遵循 draft-ietf-sshm-mldsa：
//     string "ssh-mldsa-44" || string ml_dsa_public_key
//   - ML-DSA + Ed25519 复合公钥遵循 draft-miller-sshm-mldsa44-ed25519-composite-sigs：
//     string "ssh-mldsa44-ed25519@openssh.com" || string(ml_dsa_pk || ed25519_pk)
//   - 复合签名同样按 draft 构造：M' = Prefix || Label || len(ctx) || ctx || SHA512(M)，
//     再分别用 ML-DSA 与 Ed25519 签名并拼接。
//   - 私钥使用面板自定义 PEM（GRAW PQ PRIVATE KEY），仅保存 32 字节种子，
//     由种子重建密钥（与复合签名草案“私钥 = 两个种子拼接”的约定一致）。

const (
	sshKeyTypeMLDSA44        = "ml-dsa-44"
	sshKeyTypeMLDSA65        = "ml-dsa-65"
	sshKeyTypeMLDSA87        = "ml-dsa-87"
	sshKeyTypeMLDSA44Ed25519 = "ml-dsa-44-ed25519"
	sshKeyTypeMLDSA65Ed25519 = "ml-dsa-65-ed25519"
	sshKeyTypeMLDSA87Ed25519 = "ml-dsa-87-ed25519"
	defaultSSHKeyType        = sshKeyTypeMLDSA44Ed25519

	// legacySSHKeyWarning 是使用非抗量子算法（Ed25519 / RSA / ECDSA）时的安全警告文案。
	legacySSHKeyWarning = "此算法不可安全，建议不要使用"

	sshAlgoMLDSA44        = "ssh-mldsa-44"
	sshAlgoMLDSA65        = "ssh-mldsa-65"
	sshAlgoMLDSA87        = "ssh-mldsa-87"
	sshAlgoMLDSA44Ed25519 = "ssh-mldsa44-ed25519@openssh.com"
	sshAlgoMLDSA65Ed25519 = "ssh-mldsa65-ed25519@openssh.com"
	sshAlgoMLDSA87Ed25519 = "ssh-mldsa87-ed25519@openssh.com"

	pqPrivatePEMType = "GRAW PQ PRIVATE KEY"

	// 复合签名的消息代表前缀与标签（见 draft-miller-sshm-mldsa44-ed25519-composite-sigs）。
	compositeSigPrefix = "CompositeAlgorithmSignatures2025"
)

// normalizeSSHKeyType 把用户输入的算法名归一化成稳定的 key_type 标识。
// 兼容 “ML-DSA-44 + Ed25519”、“mldsa44-ed25519”、“ssh-mldsa44-ed25519@openssh.com” 等写法。
func normalizeSSHKeyType(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return defaultSSHKeyType
	}
	s = strings.TrimSuffix(s, "@openssh.com")
	s = strings.TrimPrefix(s, "ssh-")
	compact := strings.NewReplacer("-", "", "_", "", "+", "", " ", "").Replace(s)
	switch compact {
	case "ed25519":
		return "ed25519"
	case "rsa":
		return "rsa"
	case "ecdsa":
		return "ecdsa"
	case "mldsa44":
		return sshKeyTypeMLDSA44
	case "mldsa65":
		return sshKeyTypeMLDSA65
	case "mldsa87":
		return sshKeyTypeMLDSA87
	case "mldsa44ed25519", "ed25519mldsa44":
		return sshKeyTypeMLDSA44Ed25519
	case "mldsa65ed25519", "ed25519mldsa65":
		return sshKeyTypeMLDSA65Ed25519
	case "mldsa87ed25519", "ed25519mldsa87":
		return sshKeyTypeMLDSA87Ed25519
	}
	return s
}

func isPQSSHKeyType(keyType string) bool {
	switch keyType {
	case sshKeyTypeMLDSA44, sshKeyTypeMLDSA65, sshKeyTypeMLDSA87,
		sshKeyTypeMLDSA44Ed25519, sshKeyTypeMLDSA65Ed25519, sshKeyTypeMLDSA87Ed25519:
		return true
	}
	return false
}

func isLegacySSHKeyType(keyType string) bool {
	switch keyType {
	case "ed25519", "rsa", "ecdsa":
		return true
	}
	return false
}

func isCompositePQKeyType(keyType string) bool {
	return strings.HasSuffix(keyType, "-ed25519")
}

func pqMLDSABaseType(keyType string) string {
	return strings.TrimSuffix(keyType, "-ed25519")
}

func pqSSHKeyAlgo(keyType string) string {
	switch keyType {
	case sshKeyTypeMLDSA44:
		return sshAlgoMLDSA44
	case sshKeyTypeMLDSA65:
		return sshAlgoMLDSA65
	case sshKeyTypeMLDSA87:
		return sshAlgoMLDSA87
	case sshKeyTypeMLDSA44Ed25519:
		return sshAlgoMLDSA44Ed25519
	case sshKeyTypeMLDSA65Ed25519:
		return sshAlgoMLDSA65Ed25519
	case sshKeyTypeMLDSA87Ed25519:
		return sshAlgoMLDSA87Ed25519
	}
	return ""
}

func pqCompositeLabel(keyType string) string {
	switch keyType {
	case sshKeyTypeMLDSA44Ed25519:
		return "COMPSIG-MLDSA44-Ed25519-SHA512"
	case sshKeyTypeMLDSA65Ed25519:
		return "COMPSIG-MLDSA65-Ed25519-SHA512"
	case sshKeyTypeMLDSA87Ed25519:
		return "COMPSIG-MLDSA87-Ed25519-SHA512"
	}
	return ""
}

// pqMLDSAOps 抹平 44/65/87 三套参数集的类型差异，便于共用生成/签名/验签逻辑。
type pqMLDSAOps struct {
	publicKeySize  int
	signatureSize  int
	seedSize       int
	generate       func() (seed, pub []byte, err error)
	newKeyFromSeed func(seed []byte) (pub, priv []byte, err error)
	sign           func(priv, msg, ctx []byte) ([]byte, error)
	verify         func(pub, msg, ctx, sig []byte) bool
}

func pqMLDSAOpsForBase(base string) (*pqMLDSAOps, error) {
	switch base {
	case sshKeyTypeMLDSA44:
		return &pqMLDSAOps{
			publicKeySize: mldsa44.PublicKeySize,
			signatureSize: mldsa44.SignatureSize,
			seedSize:      mldsa44.SeedSize,
			generate: func() ([]byte, []byte, error) {
				pk, sk, err := mldsa44.GenerateKey(rand.Reader)
				if err != nil {
					return nil, nil, err
				}
				return append([]byte(nil), sk.Seed()...), pk.Bytes(), nil
			},
			newKeyFromSeed: func(seed []byte) ([]byte, []byte, error) {
				if len(seed) != mldsa44.SeedSize {
					return nil, nil, fmt.Errorf("ML-DSA-44 种子长度非法: %d", len(seed))
				}
				var s [mldsa44.SeedSize]byte
				copy(s[:], seed)
				pk, sk := mldsa44.NewKeyFromSeed(&s)
				return pk.Bytes(), sk.Bytes(), nil
			},
			sign: func(priv, msg, ctx []byte) ([]byte, error) {
				sk := &mldsa44.PrivateKey{}
				if err := sk.UnmarshalBinary(priv); err != nil {
					return nil, err
				}
				sig := make([]byte, mldsa44.SignatureSize)
				if err := mldsa44.SignTo(sk, msg, ctx, false, sig); err != nil {
					return nil, err
				}
				return sig, nil
			},
			verify: func(pub, msg, ctx, sig []byte) bool {
				if len(pub) != mldsa44.PublicKeySize || len(sig) != mldsa44.SignatureSize {
					return false
				}
				pk := &mldsa44.PublicKey{}
				if err := pk.UnmarshalBinary(pub); err != nil {
					return false
				}
				return mldsa44.Verify(pk, msg, ctx, sig)
			},
		}, nil
	case sshKeyTypeMLDSA65:
		return &pqMLDSAOps{
			publicKeySize: mldsa65.PublicKeySize,
			signatureSize: mldsa65.SignatureSize,
			seedSize:      mldsa65.SeedSize,
			generate: func() ([]byte, []byte, error) {
				pk, sk, err := mldsa65.GenerateKey(rand.Reader)
				if err != nil {
					return nil, nil, err
				}
				return append([]byte(nil), sk.Seed()...), pk.Bytes(), nil
			},
			newKeyFromSeed: func(seed []byte) ([]byte, []byte, error) {
				if len(seed) != mldsa65.SeedSize {
					return nil, nil, fmt.Errorf("ML-DSA-65 种子长度非法: %d", len(seed))
				}
				var s [mldsa65.SeedSize]byte
				copy(s[:], seed)
				pk, sk := mldsa65.NewKeyFromSeed(&s)
				return pk.Bytes(), sk.Bytes(), nil
			},
			sign: func(priv, msg, ctx []byte) ([]byte, error) {
				sk := &mldsa65.PrivateKey{}
				if err := sk.UnmarshalBinary(priv); err != nil {
					return nil, err
				}
				sig := make([]byte, mldsa65.SignatureSize)
				if err := mldsa65.SignTo(sk, msg, ctx, false, sig); err != nil {
					return nil, err
				}
				return sig, nil
			},
			verify: func(pub, msg, ctx, sig []byte) bool {
				if len(pub) != mldsa65.PublicKeySize || len(sig) != mldsa65.SignatureSize {
					return false
				}
				pk := &mldsa65.PublicKey{}
				if err := pk.UnmarshalBinary(pub); err != nil {
					return false
				}
				return mldsa65.Verify(pk, msg, ctx, sig)
			},
		}, nil
	case sshKeyTypeMLDSA87:
		return &pqMLDSAOps{
			publicKeySize: mldsa87.PublicKeySize,
			signatureSize: mldsa87.SignatureSize,
			seedSize:      mldsa87.SeedSize,
			generate: func() ([]byte, []byte, error) {
				pk, sk, err := mldsa87.GenerateKey(rand.Reader)
				if err != nil {
					return nil, nil, err
				}
				return append([]byte(nil), sk.Seed()...), pk.Bytes(), nil
			},
			newKeyFromSeed: func(seed []byte) ([]byte, []byte, error) {
				if len(seed) != mldsa87.SeedSize {
					return nil, nil, fmt.Errorf("ML-DSA-87 种子长度非法: %d", len(seed))
				}
				var s [mldsa87.SeedSize]byte
				copy(s[:], seed)
				pk, sk := mldsa87.NewKeyFromSeed(&s)
				return pk.Bytes(), sk.Bytes(), nil
			},
			sign: func(priv, msg, ctx []byte) ([]byte, error) {
				sk := &mldsa87.PrivateKey{}
				if err := sk.UnmarshalBinary(priv); err != nil {
					return nil, err
				}
				sig := make([]byte, mldsa87.SignatureSize)
				if err := mldsa87.SignTo(sk, msg, ctx, false, sig); err != nil {
					return nil, err
				}
				return sig, nil
			},
			verify: func(pub, msg, ctx, sig []byte) bool {
				if len(pub) != mldsa87.PublicKeySize || len(sig) != mldsa87.SignatureSize {
					return false
				}
				pk := &mldsa87.PublicKey{}
				if err := pk.UnmarshalBinary(pub); err != nil {
					return false
				}
				return mldsa87.Verify(pk, msg, ctx, sig)
			},
		}, nil
	}
	return nil, fmt.Errorf("不支持的抗量子密钥算法: %s", base)
}

// pqMLDSAKeyGen 生成指定参数集的密钥，返回种子与公钥字节。
func pqMLDSAKeyGen(ops *pqMLDSAOps) (seed, pub []byte, err error) {
	return ops.generate()
}

// pqPrivateKeyStore 是自定义 PEM 中保存的私钥内容（只存种子）。
type pqPrivateKeyStore struct {
	KeyType     string `json:"key_type"`
	Algorithm   string `json:"algorithm"`
	MLDSASeed   string `json:"mldsa_seed"`
	Ed25519Seed string `json:"ed25519_seed,omitempty"`
}

// pqSSHPublicKey 实现 ssh.PublicKey，支持纯 ML-DSA 与 ML-DSA + Ed25519 复合公钥。
type pqSSHPublicKey struct {
	keyType string
	algo    string
	rawPub  []byte // 纯 ML-DSA 为 ML-DSA 公钥；复合为 mldsa_pk || ed25519_pk
	ops     *pqMLDSAOps
}

func (k *pqSSHPublicKey) Type() string { return k.algo }

func (k *pqSSHPublicKey) Marshal() []byte {
	return ssh.Marshal(struct {
		Name string
		Key  []byte
	}{k.algo, k.rawPub})
}

func (k *pqSSHPublicKey) Verify(data []byte, sig *ssh.Signature) error {
	if sig == nil {
		return errors.New("ssh: nil signature")
	}
	if sig.Format != k.algo {
		return fmt.Errorf("ssh: signature type %q for key type %q", sig.Format, k.algo)
	}
	if !isCompositePQKeyType(k.keyType) {
		if len(k.rawPub) != k.ops.publicKeySize {
			return errors.New("ssh: invalid ML-DSA public key length")
		}
		if !k.ops.verify(k.rawPub, data, nil, sig.Blob) {
			return errors.New("ssh: ML-DSA signature did not verify")
		}
		return nil
	}
	// 复合签名：mldsa_sig || ed25519_sig，签名对象为 M'。
	if len(k.rawPub) != k.ops.publicKeySize+ed25519.PublicKeySize {
		return errors.New("ssh: invalid composite public key length")
	}
	mlPub := k.rawPub[:k.ops.publicKeySize]
	edPub := ed25519.PublicKey(k.rawPub[k.ops.publicKeySize:])
	if len(sig.Blob) != k.ops.signatureSize+ed25519.SignatureSize {
		return errors.New("ssh: invalid composite signature length")
	}
	mldsaSig := sig.Blob[:k.ops.signatureSize]
	edSig := sig.Blob[k.ops.signatureSize:]
	label := pqCompositeLabel(k.keyType)
	mPrime := buildCompositeMessage(label, data)
	if !k.ops.verify(mlPub, mPrime, []byte(label), mldsaSig) {
		return errors.New("ssh: ML-DSA component signature did not verify")
	}
	if !ed25519.Verify(edPub, mPrime, edSig) {
		return errors.New("ssh: Ed25519 component signature did not verify")
	}
	return nil
}

// pqSSHSigner 实现 ssh.Signer，并保留解析后的种子以便落盘。
type pqSSHSigner struct {
	store  pqPrivateKeyStore
	ops    *pqMLDSAOps
	pub    *pqSSHPublicKey
	mlPriv []byte
	edPriv ed25519.PrivateKey
}

func (s *pqSSHSigner) PublicKey() ssh.PublicKey { return s.pub }

func (s *pqSSHSigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	if !isCompositePQKeyType(s.store.KeyType) {
		blob, err := s.ops.sign(s.mlPriv, data, nil)
		if err != nil {
			return nil, err
		}
		return &ssh.Signature{Format: s.pub.algo, Blob: blob}, nil
	}
	label := pqCompositeLabel(s.store.KeyType)
	mPrime := buildCompositeMessage(label, data)
	mldsaSig, err := s.ops.sign(s.mlPriv, mPrime, []byte(label))
	if err != nil {
		return nil, err
	}
	edSig := ed25519.Sign(s.edPriv, mPrime)
	blob := make([]byte, 0, len(mldsaSig)+len(edSig))
	blob = append(blob, mldsaSig...)
	blob = append(blob, edSig...)
	return &ssh.Signature{Format: s.pub.algo, Blob: blob}, nil
}

// buildCompositeMessage 计算复合签名的消息代表 M'。
func buildCompositeMessage(label string, data []byte) []byte {
	sum := sha512.Sum512(data)
	out := make([]byte, 0, len(compositeSigPrefix)+len(label)+1+len(sum))
	out = append(out, compositeSigPrefix...)
	out = append(out, label...)
	out = append(out, 0) // ctx 为空串
	out = append(out, sum[:]...)
	return out
}

// generatePQSSHSigner 生成抗量子密钥对。
func generatePQSSHSigner(keyType string) (*pqSSHSigner, error) {
	base := pqMLDSABaseType(keyType)
	ops, err := pqMLDSAOpsForBase(base)
	if err != nil {
		return nil, err
	}
	mlSeed, _, err := pqMLDSAKeyGen(ops)
	if err != nil {
		return nil, err
	}
	store := pqPrivateKeyStore{
		KeyType:   keyType,
		Algorithm: pqSSHKeyAlgo(keyType),
	}
	var edSeed []byte
	if isCompositePQKeyType(keyType) {
		seed := make([]byte, ed25519.SeedSize)
		if _, rerr := rand.Read(seed); rerr != nil {
			return nil, rerr
		}
		edSeed = seed
	}
	return buildPQSSHSigner(store, mlSeed, edSeed)
}

// buildPQSSHSigner 由保存的种子重建密钥对/signer（同时用于生成与从 PEM 恢复）。
func buildPQSSHSigner(store pqPrivateKeyStore, mlSeed, edSeed []byte) (*pqSSHSigner, error) {
	keyType := normalizeSSHKeyType(store.KeyType)
	if !isPQSSHKeyType(keyType) {
		return nil, fmt.Errorf("不支持的抗量子密钥类型: %s", store.KeyType)
	}
	algo := pqSSHKeyAlgo(keyType)
	if algo == "" {
		return nil, fmt.Errorf("不支持的抗量子密钥算法: %s", keyType)
	}
	ops, err := pqMLDSAOpsForBase(pqMLDSABaseType(keyType))
	if err != nil {
		return nil, err
	}
	mlPub, mlPriv, err := ops.newKeyFromSeed(mlSeed)
	if err != nil {
		return nil, err
	}
	signer := &pqSSHSigner{
		store: pqPrivateKeyStore{
			KeyType:     keyType,
			Algorithm:   algo,
			MLDSASeed:   base64.StdEncoding.EncodeToString(mlSeed),
			Ed25519Seed: base64.StdEncoding.EncodeToString(edSeed),
		},
		ops:    ops,
		mlPriv: mlPriv,
	}
	pub := &pqSSHPublicKey{keyType: keyType, algo: algo, ops: ops}
	if isCompositePQKeyType(keyType) {
		if len(edSeed) != ed25519.SeedSize {
			return nil, fmt.Errorf("Ed25519 种子长度非法: %d", len(edSeed))
		}
		edPriv := ed25519.NewKeyFromSeed(edSeed)
		edPub := edPriv.Public().(ed25519.PublicKey)
		signer.edPriv = edPriv
		pub.rawPub = append(append([]byte(nil), mlPub...), edPub...)
	} else {
		pub.rawPub = append([]byte(nil), mlPub...)
	}
	signer.pub = pub
	return signer, nil
}

// marshalPQPrivateKey 把私钥种子编码成带访问权限保护的 PEM。
func marshalPQPrivateKey(s *pqSSHSigner) ([]byte, error) {
	raw, err := json.Marshal(s.store)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: pqPrivatePEMType, Bytes: raw}), nil
}

// parsePQPrivateKey 解析面板自定义的抗量子私钥 PEM。
func parsePQPrivateKey(pemBytes []byte, passphrase string) (*pqSSHSigner, error) {
	if passphrase != "" {
		return nil, errors.New("抗量子私钥暂不支持口令加密")
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != pqPrivatePEMType {
		return nil, errors.New("不是抗量子私钥 PEM")
	}
	var store pqPrivateKeyStore
	if err := json.Unmarshal(block.Bytes, &store); err != nil {
		return nil, fmt.Errorf("解析抗量子私钥失败: %v", err)
	}
	mlSeed, err := base64.StdEncoding.DecodeString(store.MLDSASeed)
	if err != nil {
		return nil, fmt.Errorf("解析抗量子私钥种子失败: %v", err)
	}
	var edSeed []byte
	if store.Ed25519Seed != "" {
		edSeed, err = base64.StdEncoding.DecodeString(store.Ed25519Seed)
		if err != nil {
			return nil, fmt.Errorf("解析 Ed25519 种子失败: %v", err)
		}
	}
	return buildPQSSHSigner(store, mlSeed, edSeed)
}
