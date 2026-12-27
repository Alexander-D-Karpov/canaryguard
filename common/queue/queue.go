// Package queue это очередь на локальном диске: один читатель, порядок записи,
// доставка хотя бы один раз.
//
// Push возвращается, когда запись уже на диске. Next отдаёт пачку, Ack забывает
// её целиком. Если процесс упал между Next и Ack, пачка придёт ещё раз, поэтому
// получатель должен спокойно переносить повторы.
//
// Подтверждать пачку можно, только когда доставлено всё, что в ней есть. Если
// часть не ушла, зовите Retry: очередь вернётся к началу пачки.
//
// На диске лежат файлы-сегменты. Имя сегмента это номер его первой записи.
// Сегмент состоит из порций: длина, CRC-32C и одна или несколько записей. В одну
// порцию попадают записи, которые пришли одновременно: диск подтверждает их
// одним fsync, и сотня клиентов ждёт столько же, сколько один. Подтверждённая
// позиция хранится в файле ack. Сегмент удаляется, когда подтверждены все его
// записи.
//
// Каждая порция попадает на диск до начала следующей, поэтому сбой может
// оборвать только самую последнюю. Её Open отрезает сам: Push этих записей ещё
// не вернулся. Любое другое повреждение это ошибка, которую должен увидеть
// человек.
package queue

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/wake"
)

const (
	headerSize     = 8 // длина порции и её CRC
	recordHeader   = 4 // длина записи внутри порции
	maxRecord      = 16 << 20
	maxChunk       = 4 << 20 // больше берём, только если такова одна запись
	defaultSegment = 32 << 20
	defaultLimit   = 1 << 30
	segmentExt     = ".seg"
	ackFile        = "ack"
)

// ErrFull значит, что на диске уже Options.Limit байт неподтверждённых данных.
var ErrFull = fmt.Errorf("queue is full: %w", errs.Exhausted)

// ErrDamaged указывает на повреждение внутри сегмента, а не на незавершённую запись в конце.
var ErrDamaged = errors.New("queue is damaged")

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Options задаёт размеры в байтах. Нули заменяются значениями по умолчанию.
type Options struct {
	Limit   int64 // всего на диске, 1 ГБ
	Segment int64 // один файл, 32 МБ
}

type segment struct {
	first uint64 // номер первой записи
	count uint64
	size  int64
}

func (s segment) end() uint64 { return s.first + s.count }

// Queue безопасна для одновременных Push. Next и Ack зовёт один читатель.
type Queue struct {
	dir  string
	opts Options
	grew wake.Signal

	mu       sync.Mutex
	segments []segment // последний открыт на запись
	tail     *os.File
	acked    uint64 // записи с меньшим номером подтверждены
	broken   error  // запись на диск сорвалась, дальше писать нельзя

	reader reader

	pushes  chan waiting
	closing chan struct{}
	writer  sync.WaitGroup
}

type waiting struct {
	record []byte
	done   chan error
}

// Open открывает очередь в dir или создаёт новую. Недописанную последнюю запись,
// оставшуюся после сбоя, отрезает.
func Open(dir string, opts Options) (*Queue, error) {
	if opts.Limit <= 0 {
		opts.Limit = defaultLimit
	}
	if opts.Segment <= 0 {
		opts.Segment = defaultSegment
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	q := &Queue{dir: dir, opts: opts, pushes: make(chan waiting), closing: make(chan struct{})}
	if err := q.load(); err != nil {
		return nil, fmt.Errorf("open queue %s: %w", dir, err)
	}
	q.writer.Go(q.write)
	return q, nil
}

func (q *Queue) load() error {
	var err error
	if q.acked, err = readAck(filepath.Join(q.dir, ackFile)); err != nil {
		return err
	}
	firsts, err := listSegments(q.dir)
	if err != nil {
		return err
	}
	for i, first := range firsts {
		seg, err := scanSegment(q.path(first), first, i == len(firsts)-1)
		if err != nil {
			return err
		}
		q.segments = append(q.segments, seg)
	}
	if len(q.segments) == 0 {
		q.segments = []segment{{first: q.acked}}
	}
	last := q.segments[len(q.segments)-1]
	if q.acked > last.end() {
		return fmt.Errorf("%w: ack file says %d, but records end at %d", ErrDamaged, q.acked, last.end())
	}
	q.tail, err = os.OpenFile(q.path(last.first), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := q.tail.Truncate(last.size); err != nil {
		return err
	}
	if _, err := q.tail.Seek(last.size, io.SeekStart); err != nil {
		return err
	}
	q.acked = max(q.acked, q.segments[0].first)
	q.reader.next = q.acked
	return syncDir(q.dir)
}

// Push дописывает запись и ждёт, пока она окажется на диске. То, что должно
// сохраниться вместе, кладите одной записью: она пишется целиком или никак.
func (q *Queue) Push(record []byte) error {
	if len(record) == 0 || len(record) > maxRecord {
		return fmt.Errorf("record is %d bytes, want 1 to %d: %w", len(record), maxRecord, errs.Invalid)
	}
	p := waiting{record, make(chan error, 1)}
	select {
	case q.pushes <- p:
		return <-p.done
	case <-q.closing:
		return errClosed
	}
}

// write один пишет на диск. Пока идёт fsync, у канала собираются следующие, и
// он забирает их разом.
func (q *Queue) write() {
	for {
		var group []waiting
		select {
		case p := <-q.pushes:
			group = append(group, p)
		case <-q.closing:
			return
		}
		size := len(group[0].record)
	collect:
		for size < maxChunk {
			select {
			case p := <-q.pushes:
				group = append(group, p)
				size += len(p.record)
			default:
				break collect
			}
		}
		q.append(group)
	}
}

// append пишет группу одной порцией и отвечает каждому. Кому не хватило места,
// получает ErrFull.
func (q *Queue) append(group []waiting) {
	chunk := make([]byte, headerSize)
	var written []waiting
	offset, err := func() (int64, error) {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.broken != nil {
			return 0, q.broken
		}
		for _, p := range group {
			need := int64(len(chunk) + recordHeader + len(p.record))
			if q.size()+need > q.opts.Limit {
				if err := q.dropAckedTail(); err != nil {
					return 0, err
				}
			}
			if q.size()+need > q.opts.Limit {
				p.done <- ErrFull
				continue
			}
			chunk = binary.LittleEndian.AppendUint32(chunk, uint32(len(p.record)))
			chunk = append(chunk, p.record...)
			written = append(written, p)
		}
		if last := q.segments[len(q.segments)-1]; last.count > 0 && last.size+int64(len(chunk)) > q.opts.Segment && len(written) > 0 {
			if err := q.rotate(); err != nil {
				return 0, err
			}
		}
		return q.segments[len(q.segments)-1].size, nil
	}()
	if err == nil && len(written) > 0 {
		binary.LittleEndian.PutUint32(chunk, uint32(len(chunk)-headerSize))
		binary.LittleEndian.PutUint32(chunk[4:], crc32.Checksum(chunk[headerSize:], castagnoli))
		// Диск ждём без блокировки: читатель в это время работает.
		err = q.flush(chunk, offset)
	}
	if err == nil && len(written) > 0 {
		q.mu.Lock()
		last := &q.segments[len(q.segments)-1]
		last.size += int64(len(chunk))
		last.count += uint64(len(written))
		q.mu.Unlock()
		q.grew.Notify()
	}
	if err != nil {
		// До записи дело могло не дойти, тогда ответа ждёт вся группа.
		for _, p := range group {
			select {
			case p.done <- err:
			default: // уже получил ErrFull
			}
		}
		return
	}
	for _, p := range written {
		p.done <- nil
	}
}

// flush дописывает порцию в хвост. После сбоя возвращает файл к прежнему
// размеру, чтобы следующая порция не легла после обрывка.
func (q *Queue) flush(chunk []byte, offset int64) error {
	_, err := q.tail.Write(chunk)
	if err == nil {
		err = q.tail.Sync()
	}
	if err == nil {
		return nil
	}
	_, seekErr := q.tail.Seek(offset, io.SeekStart)
	if undo := errors.Join(q.tail.Truncate(offset), seekErr); undo != nil {
		q.mu.Lock()
		q.broken = fmt.Errorf("queue %s cannot be written: %w", q.dir, undo)
		q.mu.Unlock()
	}
	return fmt.Errorf("write queue: %w", err)
}

// dropAckedTail освобождает место, которое занимает последний сегмент, если всё
// в нём уже подтверждено. Обычно его держат открытым, чтобы не заводить новый
// файл после каждой пачки.
func (q *Queue) dropAckedTail() error {
	last := q.segments[len(q.segments)-1]
	if last.count == 0 || last.end() > q.acked {
		return nil
	}
	if err := q.rotate(); err != nil {
		return err
	}
	return q.removeAcked()
}

func (q *Queue) rotate() error {
	first := q.segments[len(q.segments)-1].end()
	f, err := os.OpenFile(q.path(first), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := syncDir(q.dir); err != nil {
		_ = f.Close()
		return err
	}
	_ = q.tail.Close()
	q.tail = f
	q.segments = append(q.segments, segment{first: first})
	return nil
}

type Batch struct {
	Records [][]byte
	end     uint64
}

// Next ждёт, пока появятся записи, и отдаёт не больше count штук и примерно не
// больше size байт: первая запись приходит в любом случае, остальные, пока
// помещаются. Без Ack следующий вызов вернёт записи после этой пачки, а не её
// саму.
func (q *Queue) Next(ctx context.Context, count int, size int64) (Batch, error) {
	for {
		grew := q.grew.Changed()
		b, err := q.read(count, size)
		if err != nil || len(b.Records) > 0 {
			return b, err
		}
		select {
		case <-grew:
		case <-ctx.Done():
			return Batch{}, ctx.Err()
		}
	}
}

// Retry возвращает читателя к первой неподтверждённой записи.
func (q *Queue) Retry() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.reader.close()
	q.reader.next = q.acked
}

func (q *Queue) read(count int, size int64) (Batch, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var b Batch
	for total := int64(0); len(b.Records) < count && (total < size || len(b.Records) == 0); {
		i := slices.IndexFunc(q.segments, func(s segment) bool { return q.reader.next < s.end() })
		if i < 0 {
			break
		}
		// Пропуск в номерах бывает, если человек убрал испорченный сегмент.
		q.reader.next = max(q.reader.next, q.segments[i].first)
		record, err := q.reader.read(q.path(q.segments[i].first), q.segments[i].first)
		if err != nil {
			return Batch{}, fmt.Errorf("read queue: %w", err)
		}
		b.Records = append(b.Records, record)
		total += int64(len(record))
	}
	b.end = q.reader.next
	return b, nil
}

// Ack подтверждает пачку и всё, что было до неё, и удаляет ненужные сегменты.
func (q *Queue) Ack(b Batch) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if b.end <= q.acked {
		return nil
	}
	if err := writeAck(q.dir, b.end); err != nil {
		return fmt.Errorf("ack queue: %w", err)
	}
	q.acked = b.end
	return q.removeAcked()
}

func (q *Queue) removeAcked() error {
	for len(q.segments) > 1 && q.segments[0].end() <= q.acked {
		if err := os.Remove(q.path(q.segments[0].first)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		q.segments = q.segments[1:]
	}
	return nil
}

func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return int(q.segments[len(q.segments)-1].end() - q.acked)
}

var errClosed = fmt.Errorf("queue is closed: %w", errs.Unavailable)

// Close дописывает начатое и закрывает файлы. Неподтверждённые записи останутся
// на диске. Зовите один раз.
func (q *Queue) Close() error {
	close(q.closing)
	q.writer.Wait()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.reader.close()
	q.broken = errClosed
	return q.tail.Close()
}

func (q *Queue) size() int64 {
	var total int64
	for _, s := range q.segments {
		total += s.size
	}
	return total
}

func (q *Queue) path(first uint64) string {
	return filepath.Join(q.dir, fmt.Sprintf("%020d%s", first, segmentExt))
}

type reader struct {
	next    uint64 // номер следующей записи
	file    *os.File
	buf     *bufio.Reader
	first   uint64   // первый номер в открытом сегменте
	at      uint64   // номер первой записи в pending
	pending [][]byte // остаток прочитанной порции
}

func (r *reader) read(path string, first uint64) ([]byte, error) {
	if r.file == nil || r.first != first {
		if err := r.open(path, first); err != nil {
			return nil, err
		}
	}
	for r.at+uint64(len(r.pending)) <= r.next {
		r.at += uint64(len(r.pending))
		records, err := readChunk(r.buf)
		if err != nil {
			r.close()
			return nil, err
		}
		r.pending = records
	}
	record := r.pending[r.next-r.at]
	r.next++
	return record, nil
}

func (r *reader) open(path string, first uint64) error {
	r.close()
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	r.file, r.buf, r.first, r.at = f, bufio.NewReaderSize(f, 256<<10), first, first
	return nil
}

func (r *reader) close() {
	if r.file != nil {
		_ = r.file.Close()
	}
	r.file, r.buf, r.pending = nil, nil, nil
}

var errTorn = errors.New("chunk is damaged")

// readChunk возвращает io.EOF ровно на границе порций и errTorn, если порция
// обрывается или не сходится контрольная сумма.
func readChunk(r io.Reader) ([][]byte, error) {
	var header [headerSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errTorn
		}
		return nil, err
	}
	size := binary.LittleEndian.Uint32(header[:4])
	// Нулевая длина это не порция, а нули, которыми файловая система заполнила
	// хвост файла при сбое.
	if size == 0 || size > maxChunk+maxRecord+recordHeader {
		return nil, errTorn
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errTorn
		}
		return nil, err
	}
	if crc32.Checksum(data, castagnoli) != binary.LittleEndian.Uint32(header[4:]) {
		return nil, errTorn
	}
	var records [][]byte
	for len(data) > 0 {
		if len(data) < recordHeader {
			return nil, errTorn
		}
		n := int(binary.LittleEndian.Uint32(data))
		if data = data[recordHeader:]; n > len(data) {
			return nil, errTorn
		}
		records, data = append(records, data[:n:n]), data[n:]
	}
	return records, nil
}

// scanSegment считает целые порции. Обрыв прощает только в последнем сегменте
// и только в самом конце.
func scanSegment(path string, first uint64, last bool) (segment, error) {
	f, err := os.Open(path)
	if err != nil {
		return segment{}, err
	}
	defer f.Close()
	seg := segment{first: first}
	r := bufio.NewReaderSize(f, 256<<10)
	for {
		records, err := readChunk(r)
		if errors.Is(err, io.EOF) {
			return seg, nil
		}
		if errors.Is(err, errTorn) {
			if tail, err := isTornTail(f, seg.size); err != nil {
				return segment{}, err
			} else if last && tail {
				return seg, nil
			}
			return segment{}, fmt.Errorf("%w: %s, byte %d", ErrDamaged, path, seg.size)
		}
		if err != nil {
			return segment{}, err
		}
		seg.count += uint64(len(records))
		seg.size += headerSize
		for _, r := range records {
			seg.size += int64(recordHeader + len(r))
		}
	}
}

// isTornTail отличает недописанную последнюю порцию от порчи посередине. Всё,
// что после offset, это одна порция, если она должна кончаться не раньше файла
// или если там одни нули.
func isTornTail(f *os.File, offset int64) (bool, error) {
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	rest := io.NewSectionReader(f, offset, info.Size()-offset)
	var header [headerSize]byte
	if _, err := io.ReadFull(rest, header[:]); err != nil {
		return true, nil // не поместился даже заголовок
	}
	size := int64(binary.LittleEndian.Uint32(header[:4]))
	if size > 0 && offset+headerSize+size >= info.Size() {
		return true, nil
	}
	if _, err := rest.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	r := bufio.NewReader(rest)
	for {
		b, err := r.ReadByte()
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if b != 0 {
			return false, nil
		}
	}
}

func listSegments(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var firsts []uint64
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), segmentExt)
		if !ok {
			continue
		}
		first, err := strconv.ParseUint(name, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("segment name %q: %w", e.Name(), err)
		}
		firsts = append(firsts, first)
	}
	slices.Sort(firsts)
	return firsts, nil
}

func readAck(path string) (uint64, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(string(raw), 10, 64)
}

// writeAck заменяет файл через переименование, чтобы сбой не оставил обрывок.
func writeAck(dir string, position uint64) error {
	tmp := filepath.Join(dir, ackFile+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(strconv.FormatUint(position, 10))
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, ackFile)); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
