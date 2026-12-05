package videothumb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// MP4 索引快速路径
//
// 115 上的大 MP4 基本是 mdat 在前、moov（索引）在尾部。逐帧远程 -ss 每次都要
// 重新读一遍几 MB 的 moov：25 帧就是几百 MB 的重复下载。
// 这里只读一次 moov，按样本表算出每帧「前一个关键帧 → 目标帧」的精确字节范围，
// 拼成稀疏本地文件让 ffmpeg 本地抽帧。任何一步不支持都返回 errFastPathUnavailable，
// 由调用方回退到逐帧远程读取。
// ---------------------------------------------------------------------------

const (
	mp4IndexHeadBytes = 1 << 20   // 文件头识别 + faststart moov
	mp4IndexTailBytes = 16 << 20  // moov 常在尾部
	mp4IndexMaxMoov   = 48 << 20  // moov 超过这个大小放弃
	mp4IndexMaxRange  = 24 << 20  // 单帧读取上限
	mp4IndexMaxTotal  = 256 << 20 // 所有数据段合计上限
	mp4IndexWorkers   = 2         // 同一文件并发读取数
	mp4IndexAttempts  = 3         // 每段数据读取尝试次数
	mp4IndexMargin    = 1.5       // 每帧多取的秒数（B 帧重排）
	mp4IndexMaxSkip   = 5.0       // 本地抽帧结果晚于目标多少秒判为失效
	mp4TailSlack      = 64 * 1024 // moov 之后允许的残留字节
)

// errFastPathUnavailable 表示这份文件无法走某条快速路径，调用方应回退。
type fastPathError struct{ msg string }

func (e *fastPathError) Error() string { return e.msg }

func fastPathUnavailable(format string, args ...any) error {
	return &fastPathError{msg: fmt.Sprintf(format, args...)}
}

func isFastPathUnavailable(err error) bool {
	var fe *fastPathError
	return errors.As(err, &fe)
}

var mp4TopLevel = map[string]bool{
	"ftyp": true, "styp": true, "moov": true, "free": true,
	"skip": true, "wide": true, "mdat": true, "sidx": true,
}

var mp4ContainerBoxes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true,
	"stbl": true, "edts": true, "dinf": true, "udta": true, "mvex": true,
}

type mp4Box struct {
	kind    string
	payload int // 负载起点
	end     int // box 终点
}

func mp4Uint(buf []byte, pos, size int) uint64 {
	if pos < 0 || pos+size > len(buf) {
		return 0
	}
	switch size {
	case 1:
		return uint64(buf[pos])
	case 2:
		return uint64(binary.BigEndian.Uint16(buf[pos:]))
	case 4:
		return uint64(binary.BigEndian.Uint32(buf[pos:]))
	case 8:
		return binary.BigEndian.Uint64(buf[pos:])
	}
	return 0
}

func mp4Boxes(buf []byte, start, end int) []mp4Box {
	var out []mp4Box
	pos := start
	limit := end
	if limit > len(buf) {
		limit = len(buf)
	}
	for pos+8 <= limit {
		size := int(mp4Uint(buf, pos, 4))
		kind := string(buf[pos+4 : pos+8])
		header := 8
		if size == 1 {
			if pos+16 > limit {
				return out
			}
			size = int(mp4Uint(buf, pos+8, 8))
			header = 16
		} else if size == 0 {
			size = limit - pos
		}
		if size < header || pos+size > limit {
			return out
		}
		out = append(out, mp4Box{kind: kind, payload: pos + header, end: pos + size})
		pos += size
	}
	return out
}

func mp4Find(buf []byte, start, end int, name string) (mp4Box, bool) {
	for _, box := range mp4Boxes(buf, start, end) {
		if box.kind == name {
			return box, true
		}
		if mp4ContainerBoxes[box.kind] {
			if found, ok := mp4Find(buf, box.payload, box.end, name); ok {
				return found, true
			}
		}
	}
	return mp4Box{}, false
}

func mp4TimescaleDuration(buf []byte, box mp4Box) (uint64, uint64) {
	p := box.payload
	version := byte(0)
	if p < len(buf) {
		version = buf[p]
	}
	if version == 1 {
		return mp4Uint(buf, p+20, 4), mp4Uint(buf, p+24, 8)
	}
	return mp4Uint(buf, p+12, 4), mp4Uint(buf, p+16, 4)
}

func mp4VideoTrack(buf []byte, moov mp4Box) (mp4Box, bool) {
	for _, trak := range mp4Boxes(buf, moov.payload, moov.end) {
		if trak.kind != "trak" {
			continue
		}
		if hdlr, ok := mp4Find(buf, trak.payload, trak.end, "hdlr"); ok {
			if hdlr.payload+12 <= len(buf) && string(buf[hdlr.payload+8:hdlr.payload+12]) == "vide" {
				return trak, true
			}
		}
	}
	return mp4Box{}, false
}

// mp4Table 读取 stts(8)/stsc(12)/stss(4) 这类「4 字节字段 × width/4」的表格。
func mp4Table(buf []byte, stbl mp4Box, name string, width int) [][]uint64 {
	box, ok := mp4Find(buf, stbl.payload, stbl.end, name)
	if !ok {
		return nil
	}
	count := int(mp4Uint(buf, box.payload+4, 4))
	pos := box.payload + 8
	rows := make([][]uint64, 0, count)
	for i := 0; i < count && i < 1_000_000; i++ {
		if pos+width > box.end || pos+width > len(buf) {
			break
		}
		row := make([]uint64, width/4)
		for j := range row {
			row[j] = mp4Uint(buf, pos+j*4, 4)
		}
		rows = append(rows, row)
		pos += width
	}
	return rows
}

func mp4ChunkOffsets(buf []byte, stbl mp4Box) []uint64 {
	for _, name := range []string{"stco", "co64"} {
		box, ok := mp4Find(buf, stbl.payload, stbl.end, name)
		if !ok {
			continue
		}
		count := int(mp4Uint(buf, box.payload+4, 4))
		step := 4
		if name == "co64" {
			step = 8
		}
		pos := box.payload + 8
		offsets := make([]uint64, 0, count)
		for i := 0; i < count && i < 5_000_000; i++ {
			if pos+step > box.end || pos+step > len(buf) {
				break
			}
			offsets = append(offsets, mp4Uint(buf, pos, step))
			pos += step
		}
		return offsets
	}
	return nil
}

func mp4SampleAt(stts [][]uint64, ticks uint64) int {
	if len(stts) == 0 {
		return -1
	}
	index := 0
	var elapsed uint64
	for _, row := range stts {
		count, delta := row[0], uint64(0)
		if len(row) > 1 {
			delta = row[1]
		}
		if delta == 0 {
			index += int(count)
			continue
		}
		span := count * delta
		if ticks < elapsed+span {
			return index + int((ticks-elapsed)/delta)
		}
		index += int(count)
		elapsed += span
	}
	if index > 0 {
		return index - 1
	}
	return 0
}

func mp4SampleTime(stts [][]uint64, sample int) uint64 {
	var elapsed uint64
	index := 0
	for _, row := range stts {
		count := int(row[0])
		delta := uint64(0)
		if len(row) > 1 {
			delta = row[1]
		}
		if sample < index+count {
			return elapsed + uint64(sample-index)*delta
		}
		index += count
		elapsed += uint64(count) * delta
	}
	return elapsed
}

// mp4SampleTables moov 里解析出的视频轨样本表。
type mp4SampleTables struct {
	duration      float64 // 秒
	trackDuration float64 // tick
	trackScale    float64
	sampleSizes   []uint64
	chunkOffsets  []uint64
	chunkStarts   [][2]int // (该 chunk 的第一个样本序号, chunk 序号)
	firstSamples  []int
	stts          [][]uint64
	syncs         []int // 关键帧样本序号（0 起）
}

// mp4SpriteIndex 一份可复用的 MP4 索引。
type mp4SpriteIndex struct {
	duration  float64
	fileSize  int64
	buffer    []byte // moov 所在缓冲区
	bufOffset int64  // 缓冲区在文件中的起点
	tables    mp4SampleTables
	head      []byte // 文件头（moov 在尾部时，本地文件仍需 ftyp/mdat 头）
}

func parseMP4Tables(buf []byte, moov mp4Box) (*mp4SampleTables, error) {
	mvhd, ok := mp4Find(buf, moov.payload, moov.end, "mvhd")
	if !ok {
		return nil, fastPathUnavailable("索引里没有 mvhd")
	}
	movieScale, movieDuration := mp4TimescaleDuration(buf, mvhd)
	if movieScale == 0 || movieDuration == 0 {
		return nil, fastPathUnavailable("mvhd 时长无效")
	}
	track, ok := mp4VideoTrack(buf, moov)
	if !ok {
		return nil, fastPathUnavailable("没有视频轨道")
	}
	mdhd, ok1 := mp4Find(buf, track.payload, track.end, "mdhd")
	stbl, ok2 := mp4Find(buf, track.payload, track.end, "stbl")
	if !ok1 || !ok2 {
		return nil, fastPathUnavailable("视频轨缺少 mdhd/stbl")
	}
	trackScale, trackDuration := mp4TimescaleDuration(buf, mdhd)
	if trackScale == 0 || trackDuration == 0 {
		return nil, fastPathUnavailable("mdhd 时长无效")
	}
	offsets := mp4ChunkOffsets(buf, stbl)
	if len(offsets) == 0 {
		return nil, fastPathUnavailable("没有 stco/co64 数据块偏移")
	}
	stts := mp4Table(buf, stbl, "stts", 8)
	stsc := mp4Table(buf, stbl, "stsc", 12)
	if len(stts) == 0 || len(stsc) == 0 {
		return nil, fastPathUnavailable("缺少 stts/stsc 时间表")
	}
	sizes, err := mp4SampleSizes(buf, stbl)
	if err != nil {
		return nil, err
	}
	var total uint64
	for _, row := range stts {
		total += row[0]
	}
	if total < uint64(len(sizes)) {
		return nil, fastPathUnavailable("stts 样本数少于 stsz")
	}
	var syncs []int
	for _, row := range mp4Table(buf, stbl, "stss", 4) {
		if row[0] > 0 {
			syncs = append(syncs, int(row[0])-1)
		}
	}

	chunkStarts := make([][2]int, 0, len(offsets))
	sample := 0
	for i, row := range stsc {
		firstChunk := int(row[0])
		if firstChunk < 1 {
			firstChunk = 1
		}
		perChunk := 1
		if len(row) > 1 && row[1] > 0 {
			perChunk = int(row[1])
		}
		nextChunk := len(offsets) + 1
		if i+1 < len(stsc) {
			nextChunk = int(stsc[i+1][0])
		}
		chunk := firstChunk
		if chunk < len(chunkStarts)+1 {
			chunk = len(chunkStarts) + 1
		}
		for chunk < nextChunk && chunk <= len(offsets) {
			chunkStarts = append(chunkStarts, [2]int{sample, chunk - 1})
			sample += perChunk
			chunk++
		}
	}
	if sample < len(sizes) {
		return nil, fastPathUnavailable("stsc 样本映射不完整")
	}
	if len(chunkStarts) == 0 {
		return nil, fastPathUnavailable("stsc 为空")
	}
	firstSamples := make([]int, len(chunkStarts))
	for i, item := range chunkStarts {
		firstSamples[i] = item[0]
	}
	return &mp4SampleTables{
		duration:      float64(movieDuration) / float64(movieScale),
		trackDuration: float64(trackDuration),
		trackScale:    float64(trackScale),
		sampleSizes:   sizes,
		chunkOffsets:  offsets,
		chunkStarts:   chunkStarts,
		firstSamples:  firstSamples,
		stts:          stts,
		syncs:         syncs,
	}, nil
}

func mp4SampleSizes(buf []byte, stbl mp4Box) ([]uint64, error) {
	box, ok := mp4Find(buf, stbl.payload, stbl.end, "stsz")
	if !ok {
		if _, hasStz2 := mp4Find(buf, stbl.payload, stbl.end, "stz2"); hasStz2 {
			return nil, fastPathUnavailable("MP4 使用 stz2 样本表，暂不支持")
		}
		return nil, fastPathUnavailable("MP4 没有 stsz 样本表")
	}
	if box.payload+12 > box.end || box.payload+12 > len(buf) {
		return nil, fastPathUnavailable("stsz 样本表不完整")
	}
	constant := mp4Uint(buf, box.payload+4, 4)
	count := int(mp4Uint(buf, box.payload+8, 4))
	if count <= 0 || count > 5_000_000 {
		return nil, fastPathUnavailable("样本数量异常（%d）", count)
	}
	if constant > 0 {
		sizes := make([]uint64, count)
		for i := range sizes {
			sizes[i] = constant
		}
		return sizes, nil
	}
	if box.payload+12+count*4 > box.end || box.payload+12+count*4 > len(buf) {
		return nil, fastPathUnavailable("stsz 样本表被截断")
	}
	sizes := make([]uint64, count)
	for i := 0; i < count; i++ {
		sizes[i] = mp4Uint(buf, box.payload+12+i*4, 4)
	}
	return sizes, nil
}

func looksLikeMP4(buf []byte) bool {
	if len(buf) < 8 {
		return false
	}
	return mp4TopLevel[string(buf[4:8])] && mp4Uint(buf, 0, 4) >= 8
}

// findHeadMoov 在文件头缓冲区里按顶层 box 顺序查找 moov。
func findHeadMoov(buf []byte) (start, size int, ok bool) {
	pos := 0
	for pos+8 <= len(buf) {
		boxSize := int(mp4Uint(buf, pos, 4))
		kind := string(buf[pos+4 : pos+8])
		header := 8
		if boxSize == 1 {
			if pos+16 > len(buf) {
				return 0, 0, false
			}
			boxSize = int(mp4Uint(buf, pos+8, 8))
			header = 16
		} else if boxSize == 0 {
			return 0, 0, false
		}
		if boxSize < header {
			return 0, 0, false
		}
		if kind == "moov" {
			return pos, boxSize, true
		}
		if pos+boxSize > len(buf) {
			return 0, 0, false
		}
		pos += boxSize
	}
	return 0, 0, false
}

// findTailMoov 在文件尾缓冲区里找结束位置贴近文件尾的 moov。
func findTailMoov(buf []byte) (start, size int, ok bool) {
	index := 0
	for {
		found := bytes.Index(buf[index:], []byte("moov"))
		if found < 0 {
			return 0, 0, false
		}
		found += index
		start := found - 4
		if start >= 0 {
			boxSize := int(mp4Uint(buf, start, 4))
			if boxSize >= 8 && boxSize <= mp4IndexMaxMoov && start+boxSize >= len(buf)-mp4TailSlack {
				return start, boxSize, true
			}
		}
		index = found + 4
	}
}

// prepareMP4Index 读取并解析 MP4 索引（只读文件头，必要时补读文件尾）。
func prepareMP4Index(ctx context.Context, r reader, fileSize int64) (*mp4SpriteIndex, error) {
	if fileSize <= 0 {
		return nil, fastPathUnavailable("没有文件大小")
	}
	headLen := min64(mp4IndexHeadBytes, fileSize)
	head, err := r.read(ctx, 0, headLen)
	if err != nil {
		return nil, err
	}
	if !looksLikeMP4(head) {
		return nil, fastPathUnavailable("文件头不是 MP4")
	}
	if start, size, ok := findHeadMoov(head); ok {
		if size > mp4IndexMaxMoov {
			return nil, fastPathUnavailable("moov 有 %dMB，过大", size>>20)
		}
		buffer, bufOffset := head, int64(0)
		if start+size > len(head) {
			// faststart 文件：moov 在头部但大于头缓冲区，按大小精确补读。
			buffer, err = r.read(ctx, int64(start), int64(size))
			if err != nil {
				return nil, err
			}
			bufOffset = int64(start)
		}
		tables, err := parseMP4Tables(buffer, mp4Box{kind: "moov", payload: start + 8 - int(bufOffset), end: start + size - int(bufOffset)})
		if err != nil {
			return nil, err
		}
		index := &mp4SpriteIndex{duration: tables.duration, fileSize: fileSize, buffer: buffer, bufOffset: bufOffset, tables: *tables}
		if bufOffset != 0 {
			index.head = head
		}
		return index, nil
	}

	// mdat 在前：moov 在文件尾部。
	tailLen := min64(mp4IndexTailBytes, fileSize)
	tail, err := r.read(ctx, fileSize-tailLen, tailLen)
	if err != nil {
		return nil, err
	}
	if _, _, ok := findTailMoov(tail); !ok && mp4IndexMaxMoov > len(tail) {
		// moov 可能比默认尾部窗口大（4K 视频样本表十几 MB），按上限补读一次。
		want := min64(mp4IndexMaxMoov+mp4TailSlack, fileSize)
		if want > tailLen {
			tail, err = r.read(ctx, fileSize-want, want)
			if err != nil {
				return nil, err
			}
		}
	}
	start, size, ok := findTailMoov(tail)
	if !ok {
		return nil, fastPathUnavailable("文件尾部没有找到 moov")
	}
	if start+size > len(tail) {
		want := min64(int64(size+mp4TailSlack), fileSize)
		tail, err = r.read(ctx, fileSize-want, want)
		if err != nil {
			return nil, err
		}
		start, size, ok = findTailMoov(tail)
		if !ok || start+size > len(tail) {
			return nil, fastPathUnavailable("moov 超出数据窗口")
		}
	}
	bufOffset := fileSize - int64(len(tail))
	tables, err := parseMP4Tables(tail, mp4Box{kind: "moov", payload: start + 8, end: start + size})
	if err != nil {
		return nil, err
	}
	return &mp4SpriteIndex{
		duration: tables.duration, fileSize: fileSize,
		buffer: tail, bufOffset: bufOffset, tables: *tables, head: head,
	}, nil
}

// byteRanges 把时间点换算成 (偏移, 长度)：从前一个关键帧到目标帧之后一点。
func (idx *mp4SpriteIndex) byteRanges(positions []float64) ([][2]int64, error) {
	tables := &idx.tables
	var marginTicks uint64
	if idx.duration > 0 {
		marginTicks = uint64(mp4IndexMargin * tables.trackDuration / idx.duration)
	}
	ranges := make([][2]int64, 0, len(positions))
	for _, position := range positions {
		if idx.duration <= 0 {
			return nil, fastPathUnavailable("时长为零")
		}
		tick := uint64(maxFloat(0, position) / idx.duration * tables.trackDuration)
		sample := mp4SampleAt(tables.stts, tick)
		if sample < 0 {
			return nil, fastPathUnavailable("样本时间表为空")
		}
		sample = clampInt(sample, 0, len(tables.sampleSizes)-1)
		endSample := mp4SampleAt(tables.stts, tick+marginTicks)
		if endSample < 0 {
			endSample = sample
		}
		endSample = clampInt(endSample, sample, len(tables.sampleSizes)-1)
		key := sample
		if len(tables.syncs) > 0 {
			i := sort.SearchInts(tables.syncs, sample+1) - 1
			if i < 0 {
				return nil, fastPathUnavailable("目标时间点在首个关键帧之前")
			}
			key = tables.syncs[i]
		}
		start, err := idx.sampleOffset(key)
		if err != nil {
			return nil, err
		}
		endOffset, err := idx.sampleOffset(endSample)
		if err != nil {
			return nil, err
		}
		end := endOffset + int64(tables.sampleSizes[endSample])
		if end <= start || end > idx.fileSize {
			return nil, fastPathUnavailable("样本偏移超出文件大小")
		}
		ranges = append(ranges, [2]int64{start, end - start})
	}
	return ranges, nil
}

func (idx *mp4SpriteIndex) frameSkipLimit() float64 {
	tables := &idx.tables
	if tables.trackScale <= 0 || len(tables.syncs) < 2 {
		return mp4IndexMaxSkip
	}
	var gaps []float64
	var prev uint64
	have := false
	limit := minInt(len(tables.syncs), 200)
	for _, sample := range tables.syncs[:limit] {
		cur := mp4SampleTime(tables.stts, sample)
		if have {
			gaps = append(gaps, float64(cur-prev)/tables.trackScale)
		}
		prev = cur
		have = true
	}
	if len(gaps) == 0 {
		return mp4IndexMaxSkip
	}
	sort.Float64s(gaps)
	median := gaps[len(gaps)/2]
	return maxFloat(mp4IndexMaxSkip, minFloat(20.0, median*1.5))
}

func (idx *mp4SpriteIndex) sampleOffset(sample int) (int64, error) {
	tables := &idx.tables
	if sample < 0 || sample >= len(tables.sampleSizes) {
		return 0, fastPathUnavailable("样本序号超出范围")
	}
	i := sort.SearchInts(tables.firstSamples, sample+1) - 1
	if i < 0 {
		return 0, fastPathUnavailable("样本不在任何数据块中")
	}
	first, chunk := tables.chunkStarts[i][0], tables.chunkStarts[i][1]
	if chunk >= len(tables.chunkOffsets) || first > sample {
		return 0, fastPathUnavailable("数据块表不完整")
	}
	offset := int64(tables.chunkOffsets[chunk])
	for j := first; j < sample; j++ {
		offset += int64(tables.sampleSizes[j])
	}
	return offset, nil
}

// extractSpriteFrames 通过 MP4 索引取回全部帧。
func (idx *mp4SpriteIndex) extractSpriteFrames(ctx context.Context, cfg Config, r reader, positions []float64, cellWidth, decodeWorkers int) ([][]byte, error) {
	ranges, err := idx.byteRanges(positions)
	if err != nil {
		return nil, err
	}
	var total int64
	for _, rg := range ranges {
		if rg[1] <= 0 || rg[1] > mp4IndexMaxRange {
			return nil, fastPathUnavailable("单帧需要读取 %dKB，超出快速路径范围", rg[1]>>10)
		}
		total += rg[1]
	}
	if total > mp4IndexMaxTotal {
		return nil, fastPathUnavailable("需要读取 %dMB，超过快速路径上限", total>>20)
	}

	chunks, err := fetchRanges(ctx, r, ranges, mp4IndexWorkers)
	if err != nil {
		return nil, err
	}
	tmpdir, err := os.MkdirTemp(tempRoot(), temporaryPrefix+"sprite-index-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpdir)
	localPath := filepath.Join(tmpdir, "video.mp4")
	if err := idx.buildSparseFile(localPath, ranges, chunks); err != nil {
		return nil, err
	}
	return extractLocalFrames(ctx, cfg, localPath, positions, cellWidth, decodeWorkers, idx.frameSkipLimit())
}

// buildSparseFile 把 moov 缓冲区与各数据段写进稀疏文件。
func (idx *mp4SpriteIndex) buildSparseFile(local string, ranges [][2]int64, chunks [][]byte) error {
	f, err := os.Create(local)
	if err != nil {
		return err
	}
	defer f.Close()
	markSparse(f)
	if err := f.Truncate(idx.fileSize); err != nil {
		return err
	}
	if idx.head != nil && idx.bufOffset != 0 {
		if _, err := f.WriteAt(idx.head, 0); err != nil {
			return err
		}
	}
	if _, err := f.WriteAt(idx.buffer, idx.bufOffset); err != nil {
		return err
	}
	for i, rg := range ranges {
		if rg[0]+int64(len(chunks[i])) > idx.fileSize {
			return fastPathUnavailable("数据段超出文件大小")
		}
		if _, err := f.WriteAt(chunks[i], rg[0]); err != nil {
			return err
		}
	}
	return nil
}

// reader 是快速路径需要的最小读取能力（LocalRange 已满足）。
type reader interface {
	read(ctx context.Context, offset, length int64) ([]byte, error)
}

// fetchRanges 并发读取多个数据段。
//
// 相邻（或重叠）的数据段会先合并成一次请求再读回来，再按原边界切开。
// 雪碧图相邻帧落在同一个 GOP 时，这样能把 Range 请求数从「每帧一次」降到「每组一次」，
// 对 115 这类按请求计费/风控的存储收益明显；单次请求仍然受 mp4IndexMaxRange 约束。
func fetchRanges(ctx context.Context, r reader, ranges [][2]int64, workers int) ([][]byte, error) {
	if workers < 1 {
		workers = 1
	}
	out := make([][]byte, len(ranges))
	groups := groupRanges(ranges)
	errs := make([]error, len(groups))
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for gi, group := range groups {
		wg.Add(1)
		go func(gi int, members []int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[gi] = ctx.Err()
				return
			}
			defer func() { <-sem }()

			start, end := int64(1<<62), int64(0)
			for _, i := range members {
				if ranges[i][0] < start {
					start = ranges[i][0]
				}
				if ranges[i][0]+ranges[i][1] > end {
					end = ranges[i][0] + ranges[i][1]
				}
			}
			length := end - start
			var data []byte
			var lastErr error
			for attempt := 1; attempt <= mp4IndexAttempts; attempt++ {
				if ctx.Err() != nil {
					errs[gi] = ctx.Err()
					return
				}
				blob, err := r.read(ctx, start, length)
				if err == nil && int64(len(blob)) == length {
					data = blob
					break
				}
				if err == nil {
					err = fmt.Errorf("只读到 %d/%d 字节", len(blob), length)
				}
				lastErr = err
				if attempt < mp4IndexAttempts {
					select {
					case <-ctx.Done():
						errs[gi] = ctx.Err()
						return
					case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
					}
				}
			}
			if data == nil {
				errs[gi] = lastErr
				return
			}
			for _, i := range members {
				offset := ranges[i][0] - start
				out[i] = data[offset : offset+ranges[i][1]]
			}
		}(gi, group)
	}
	wg.Wait()
	for i := range out {
		if out[i] == nil {
			for gi, group := range groups {
				for _, member := range group {
					if member == i && errs[gi] != nil {
						return nil, fmt.Errorf("第 %d 段数据读取失败：%w", i+1, errs[gi])
					}
				}
			}
			return nil, fmt.Errorf("第 %d 段数据缺失", i+1)
		}
	}
	return out, nil
}

// groupRanges 把重叠或间隙很小的数据段合并成组；单组合并后不超过 mp4IndexMaxRange 的 2 倍。
func groupRanges(ranges [][2]int64) [][]int {
	if len(ranges) == 0 {
		return nil
	}
	order := make([]int, len(ranges))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool {
		return ranges[order[a]][0] < ranges[order[b]][0]
	})
	const maxGap = 2 << 20 // 间隙不超过 2MB 就一起读，避免多次小请求
	var groups [][]int
	current := []int{order[0]}
	curStart := ranges[order[0]][0]
	curEnd := ranges[order[0]][0] + ranges[order[0]][1]
	for _, i := range order[1:] {
		start := ranges[i][0]
		end := start + ranges[i][1]
		mergedEnd := end
		if curEnd > mergedEnd {
			mergedEnd = curEnd
		}
		if start <= curEnd+maxGap && mergedEnd-curStart <= mp4IndexMaxRange*2 {
			current = append(current, i)
			if mergedEnd > curEnd {
				curEnd = mergedEnd
			}
			continue
		}
		groups = append(groups, current)
		current = []int{i}
		curStart, curEnd = start, end
	}
	groups = append(groups, current)
	return groups
}

// extractLocalFrameAt 在本地文件上抽取一帧，并返回解码到的实际时间点。
//
// 稀疏文件里越过末尾的时间点没有数据时，ffmpeg 会继续往后找到下一个能解码的
// 关键帧，进程仍然返回 0，画面却是别的时间点。这里用 -progress 读 out_time，
// 让调用方据此判断抽到的帧是否离目标太远。
func extractLocalFrameAt(ctx context.Context, cfg Config, localPath string, timestamp float64, width int) ([]byte, float64, error) {
	ffmpeg, err := resolveFFmpeg(cfg)
	if err != nil {
		return nil, 0, err
	}
	pos := strconv.FormatFloat(maxFloat(timestamp, 0), 'f', 3, 64)
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,format=yuvj420p", width, width)
	release := acquireFFmpeg(cfg)
	defer release()
	runCtx, cancel := context.WithTimeout(ctx, secondsTimeout(frameTimeoutSec))
	defer cancel()
	cmd := exec.CommandContext(runCtx, ffmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin", "-progress", "pipe:2",
		"-y", "-ss", pos, "-i", localPath,
		"-map", "0:v:0", "-frames:v", "1", "-an", "-sn",
		"-vf", vf, "-q:v", "3", "-f", "mjpeg", "pipe:1")
	var stdout, stderr limitedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		if isTimeout(runErr) {
			return nil, 0, videoError("timeout", "本地抽帧超时", runErr)
		}
		return nil, 0, videoError("noframe", "ffmpeg 本地抽帧失败："+lastLine(string(stderr.Bytes())), runErr)
	}
	data, verr := validateFrame(stdout.Bytes())
	if verr != nil {
		return nil, 0, verr
	}
	return data, parseProgressOutTime(string(stderr.Bytes())), nil
}

// parseProgressOutTime 从 ffmpeg -progress 输出里读最后一个 out_time（秒）。
func parseProgressOutTime(text string) float64 {
	last := -1.0
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "out_time=") {
			continue
		}
		value := strings.TrimPrefix(line, "out_time=")
		if value == "N/A" {
			continue
		}
		// 兼容 out_time_us / out_time_ms 之外的 HH:MM:SS.micro 形式
		if strings.Contains(value, ":") {
			parts := strings.Split(value, ":")
			if len(parts) == 3 {
				h, _ := strconv.ParseFloat(parts[0], 64)
				m, _ := strconv.ParseFloat(parts[1], 64)
				s, _ := strconv.ParseFloat(parts[2], 64)
				last = h*3600 + m*60 + s
			}
			continue
		}
		if v, err := strconv.ParseFloat(value, 64); err == nil {
			last = v
		}
	}
	return last
}

// extractLocalFrames 在本地（稀疏）文件上抽帧。
// 某个位置取不到画面时先往前退几帧；仍失败则返回错误，由调用方回退远程路径。
func extractLocalFrames(ctx context.Context, cfg Config, localPath string, positions []float64, width, workers int, maxSkip float64) ([][]byte, error) {
	if workers < 1 {
		workers = 1
	}
	step := 1.0
	if len(positions) > 1 {
		step = positions[1] - positions[0]
	}
	frames := make([][]byte, len(positions))
	errs := make([]error, len(positions))
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i, pos := range positions {
		wg.Add(1)
		go func(i int, pos float64) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-sem }()
			candidates := []float64{pos}
			for back := 1; back <= 3; back++ {
				fallback := pos - step*float64(back)
				if fallback < positions[0]-0.01 {
					break
				}
				candidates = append(candidates, fallback)
			}
			var lastErr error
			for _, candidate := range candidates {
				for attempt := 0; attempt < 2; attempt++ {
					if ctx.Err() != nil {
						errs[i] = ctx.Err()
						return
					}
					data, decoded, err := extractLocalFrameAt(ctx, cfg, localPath, candidate, width)
					if err == nil {
						// 解码位置比目标晚太多，说明数据窗口不完整（稀疏文件里缺了这一段）。
						if decoded >= 0 && decoded > candidate+maxSkip {
							lastErr = fmt.Errorf("解码位置跳到 %.1fs 之后，数据窗口不完整", decoded)
							break
						}
						frames[i] = data
						return
					}
					lastErr = err
					if isVideoErrorReason(err, "noframe") {
						break // 该位置没有画面，换更早的位置
					}
					if attempt == 0 {
						continue
					}
				}
			}
			errs[i] = fmt.Errorf("本地抽帧第 %d/%d 帧失败：%v", i+1, len(positions), lastErr)
		}(i, pos)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return frames, nil
}

func isVideoErrorReason(err error, reason string) bool {
	var ve *VideoError
	if asVideoError(err, &ve) {
		return ve.Reason == reason
	}
	return false
}

// markSparse 在 Windows 上把临时文件标记为稀疏，避免中间的洞真正占盘。
func markSparse(f *os.File) {
	_ = setSparse(f)
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
