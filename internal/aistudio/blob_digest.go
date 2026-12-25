package aistudio

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"sync"

	"github.com/Mag1cFall/AIStudio2API/internal/base64simd"
	"github.com/Mag1cFall/AIStudio2API/internal/jsonscan"
)

// blobLazy 保存不可变附件的惰性解码与摘要缓存
// rawBase64 与 decodedLen 构造后只读；mu 保护 decoded 按需解码，shaOnce 保证 sum 只计算一次
type blobLazy struct {
	rawBase64  []byte
	decodedLen int
	mu         sync.Mutex
	decoded    []byte
	shaOnce    sync.Once
	sum        [sha256.Size]byte
}

// NewBlob 构造不可变附件；首次 SHA256 计算结果缓存在附件内，供选号、轮次摘要与上传复用
func NewBlob(mime string, data []byte) *Blob {
	return &Blob{MIME: mime, Data: data, lazy: &blobLazy{decodedLen: len(data)}}
}

// NewBlobWithBase64 构造附带已校验标准 Base64 切片的不可变附件，编码发送与 WAA 摘要直接复用该切片
func NewBlobWithBase64(mime string, data, rawBase64 []byte) *Blob {
	return &Blob{
		MIME: mime,
		Data: data,
		lazy: &blobLazy{rawBase64: rawBase64, decodedLen: len(data)},
	}
}

// NewLazyBlob 返回仅持有已校验标准 Base64 切片的不可变大附件，仅在调用 Bytes 时按需用 SIMD 解码
func NewLazyBlob(mime string, rawBase64 []byte) *Blob {
	decodedLen := exactBase64DecodedLen(rawBase64)
	return &Blob{
		MIME: mime,
		lazy: &blobLazy{rawBase64: rawBase64, decodedLen: decodedLen},
	}
}

func exactBase64DecodedLen(raw []byte) int {
	n := len(raw)
	if n == 0 {
		return 0
	}
	out := (n / 4) * 3
	if raw[n-1] == '=' {
		out--
		if n >= 2 && raw[n-2] == '=' {
			out--
		}
	}
	return out
}

// Empty 返回附件是否为空或不含有效字节
func (blob *Blob) Empty() bool {
	return blob == nil || blob.Size() == 0
}

// Size 返回附件的原始二进制字节数，不触发惰性 Base64 解码
func (blob *Blob) Size() int {
	if blob == nil {
		return 0
	}
	if len(blob.Data) > 0 {
		return len(blob.Data)
	}
	if blob.lazy != nil {
		return blob.lazy.decodedLen
	}
	return 0
}

// RawBase64 返回随不可变附件保存的已校验标准 Base64 切片，不可用或内容长度已变化时返回 nil
func (blob *Blob) RawBase64() []byte {
	if blob == nil || blob.lazy == nil || len(blob.lazy.rawBase64) == 0 {
		return nil
	}
	if len(blob.Data) > 0 && len(blob.Data) != blob.lazy.decodedLen {
		return nil
	}
	return blob.lazy.rawBase64
}

// Bytes 返回附件的原始二进制字节；惰性附件在首次调用时经 SIMD 解码一次并缓存在锁内
func (blob *Blob) Bytes() []byte {
	if blob == nil {
		return nil
	}
	if len(blob.Data) > 0 || blob.lazy == nil || len(blob.lazy.rawBase64) == 0 {
		return blob.Data
	}
	l := blob.lazy
	l.mu.Lock()
	if l.decoded == nil {
		dst := make([]byte, base64simd.DecodedLen(len(l.rawBase64)))
		n, err := base64simd.Decode(dst, l.rawBase64)
		if err == nil {
			l.decoded = dst[:n]
		} else {
			l.decoded = []byte{}
		}
	}
	decoded := l.decoded
	l.mu.Unlock()
	return decoded
}

// NewReader 返回附件原始字节的流式读取器：惰性大附件按块以 SIMD 流式解码，不分配整份原始字节缓冲
func (blob *Blob) NewReader() io.Reader {
	if blob == nil {
		return bytes.NewReader(nil)
	}
	if len(blob.Data) > 0 || blob.lazy == nil || len(blob.lazy.rawBase64) == 0 {
		return bytes.NewReader(blob.Data)
	}
	return &lazyBase64Reader{raw: blob.lazy.rawBase64}
}

type lazyBase64Reader struct {
	raw    []byte
	buf    [24 * 1024]byte
	bufOff int
	bufEnd int
}

func (r *lazyBase64Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.bufOff < r.bufEnd {
		n := copy(p, r.buf[r.bufOff:r.bufEnd])
		r.bufOff += n
		return n, nil
	}
	if len(r.raw) == 0 {
		return 0, io.EOF
	}
	const b64Chunk = 32 * 1024
	if len(p) >= len(r.buf) {
		inLen := min((len(p)/3)*4, len(r.raw))
		if inLen >= 4 {
			inLen &^= 3
			n, err := base64simd.Decode(p, r.raw[:inLen])
			if err != nil {
				return 0, err
			}
			r.raw = r.raw[inLen:]
			return n, nil
		}
	}
	inLen := min(b64Chunk, len(r.raw))
	n, err := base64simd.Decode(r.buf[:], r.raw[:inLen])
	if err != nil {
		return 0, err
	}
	r.raw = r.raw[inLen:]
	copied := copy(p, r.buf[:n])
	r.bufOff = copied
	r.bufEnd = n
	return copied, nil
}

// SHA256 返回附件原始字节的 SHA-256：不可变附件只计算一次，惰性大附件按 32 KiB 栈块流式解码计算不分配整份原始缓冲
func (blob *Blob) SHA256() [sha256.Size]byte {
	if blob == nil {
		return sha256.Sum256(nil)
	}
	if blob.lazy == nil {
		return sha256.Sum256(blob.Data)
	}
	if len(blob.Data) > 0 && len(blob.Data) != blob.lazy.decodedLen {
		return sha256.Sum256(blob.Data)
	}
	l := blob.lazy
	l.shaOnce.Do(func() {
		if len(blob.Data) > 0 {
			l.sum = sha256.Sum256(blob.Data)
			return
		}
		if len(l.rawBase64) == 0 {
			l.sum = sha256.Sum256(nil)
			return
		}
		h := sha256.New()
		const b64Chunk = 32 * 1024 // 4 的倍数，解码到 24 KiB 栈缓冲
		var decBuf [24 * 1024]byte
		raw := l.rawBase64
		for off := 0; off < len(raw); off += b64Chunk {
			end := min(off+b64Chunk, len(raw))
			n, err := base64simd.Decode(decBuf[:], raw[off:end])
			if err != nil {
				l.sum = sha256.Sum256(blob.Bytes())
				return
			}
			_, _ = h.Write(decBuf[:n])
		}
		h.Sum(l.sum[:0])
	})
	return l.sum
}

// Base64JSON 返回供 JSON 编码器与流式写出器复用已校验 Base64 或 SIMD 编码的包装值
func Base64JSON(blob *Blob) BlobBase64JSON {
	return BlobBase64JSON{blob: blob}
}

// BlobBase64JSON 包装内联媒体供 marshalWAAArray 与公开协议出站走 SIMD Base64 编码或零拷贝复用已校验 Base64
type BlobBase64JSON struct {
	blob *Blob
}

// AppendJSON 把带引号的标准 Base64 追加到 dst，已校验附件直接拷贝，其余走 SIMD 编码
func (b BlobBase64JSON) AppendJSON(dst []byte) []byte {
	if b.blob == nil {
		return append(dst, "null"...)
	}
	if raw := b.blob.RawBase64(); raw != nil {
		dst = slices.Grow(dst, len(raw)+2)
		dst = append(dst, '"')
		dst = append(dst, raw...)
		return append(dst, '"')
	}
	data := b.blob.Bytes()
	n := base64.StdEncoding.EncodedLen(len(data))
	dst = slices.Grow(dst, n+2)
	dst = append(dst, '"')
	start := len(dst)
	dst = dst[:start+n]
	base64simd.Encode(dst[start:], data)
	return append(dst, '"')
}

// MarshalJSON 支持标准 json.Marshal 路径走 SIMD 编码或直接复用已校验 Base64
func (b BlobBase64JSON) MarshalJSON() ([]byte, error) {
	return b.AppendJSON(nil), nil
}

// WriteJSONStringTo 把引号包裹的标准 Base64 直接流式写入 w，已校验大附件零拷贝直写，其余按 24 KiB 栈块 SIMD 编码
func (b BlobBase64JSON) WriteJSONStringTo(w io.Writer) error {
	if b.blob == nil {
		_, err := w.Write([]byte("null"))
		return err
	}
	quote := [1]byte{'"'}
	if _, err := w.Write(quote[:]); err != nil {
		return err
	}
	if raw := b.blob.RawBase64(); raw != nil {
		if _, err := w.Write(raw); err != nil {
			return err
		}
		_, err := w.Write(quote[:])
		return err
	}
	data := b.blob.Bytes()
	const rawChunk = 24 * 1024
	var encBuf [32 * 1024]byte
	for off := 0; off < len(data); off += rawChunk {
		end := min(off+rawChunk, len(data))
		n := base64.StdEncoding.EncodedLen(end - off)
		base64simd.Encode(encBuf[:n], data[off:end])
		if _, err := w.Write(encBuf[:n]); err != nil {
			return err
		}
	}
	_, err := w.Write(quote[:])
	return err
}

// estimateWAAJSON 粗略预估 wire 数组序列化所需字节数，供一次性预分配切片减少扩容拷贝
func estimateWAAJSON(v any) int {
	switch x := v.(type) {
	case nil:
		return 4
	case string:
		return len(x) + 4
	case BlobBase64JSON:
		if x.blob == nil {
			return 4
		}
		if raw := x.blob.RawBase64(); raw != nil {
			return len(raw) + 2
		}
		return base64.StdEncoding.EncodedLen(x.blob.Size()) + 2
	case []byte:
		return base64.StdEncoding.EncodedLen(len(x)) + 2
	case []any:
		n := 2 + len(x)
		for _, item := range x {
			n += estimateWAAJSON(item)
		}
		return n
	case int, int64, float64, bool:
		return 8
	default:
		return 32
	}
}

// appendWAAJSONValue 将 wire 值按与 json.NewEncoder 逐字节一致的格式追加到 dst
// 字节切片与 BlobBase64JSON 走 SIMD Base64 编码或直接复用已校验原始切片
func appendWAAJSONValue(dst []byte, v any) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return append(dst, "null"...), nil
	case string:
		return jsonscan.AppendString(dst, x), nil
	case bool:
		return strconv.AppendBool(dst, x), nil
	case int:
		return strconv.AppendInt(dst, int64(x), 10), nil
	case int64:
		return strconv.AppendInt(dst, x, 10), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, fmt.Errorf("json: unsupported value: %v", x)
		}
		encoded, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		return append(dst, encoded...), nil
	case BlobBase64JSON:
		if x.blob == nil {
			return append(dst, "null"...), nil
		}
		if raw := x.blob.RawBase64(); raw != nil {
			dst = slices.Grow(dst, len(raw)+2)
			dst = append(dst, '"')
			dst = append(dst, raw...)
			return append(dst, '"'), nil
		}
		data := x.blob.Bytes()
		n := base64.StdEncoding.EncodedLen(len(data))
		dst = slices.Grow(dst, n+2)
		dst = append(dst, '"')
		off := len(dst)
		dst = dst[:off+n]
		base64simd.Encode(dst[off:off+n], data)
		return append(dst, '"'), nil
	case []byte:
		if x == nil {
			return append(dst, "null"...), nil
		}
		n := base64.StdEncoding.EncodedLen(len(x))
		dst = slices.Grow(dst, n+2)
		dst = append(dst, '"')
		off := len(dst)
		dst = dst[:off+n]
		base64simd.Encode(dst[off:off+n], x)
		return append(dst, '"'), nil
	case []any:
		if x == nil {
			return append(dst, "null"...), nil
		}
		dst = append(dst, '[')
		for i, item := range x {
			if i > 0 {
				dst = append(dst, ',')
			}
			var err error
			dst, err = appendWAAJSONValue(dst, item)
			if err != nil {
				return nil, err
			}
		}
		return append(dst, ']'), nil
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return append(dst, encoded...), nil
	}
}

// marshalWAAArray encodes an array and returns its proof placeholder offset.
func marshalWAAArray(wire []any, field int) ([]byte, int, error) {
	buffer := make([]byte, 0, estimateWAAJSON(wire))
	buffer = append(buffer, '[')
	at := 0
	for index, item := range wire {
		if index > 0 {
			buffer = append(buffer, ',')
		}
		if index == field-1 {
			at = len(buffer)
		}
		var err error
		buffer, err = appendWAAJSONValue(buffer, item)
		if err != nil {
			return nil, 0, err
		}
	}
	return append(buffer, ']'), at, nil
}
