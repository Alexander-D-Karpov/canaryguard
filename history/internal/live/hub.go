package live

import "sync"

// Hub раздаёт сигналы по запускам: тысяча событий чужого запуска не должна
// будить тех, кто смотрит за своим.
type Hub struct {
	mu   sync.Mutex
	runs map[string]*room
}

type room struct {
	changed  chan struct{}
	watchers int
}

func NewHub() *Hub { return &Hub{runs: make(map[string]*room)} }

type Watcher struct {
	hub  *Hub
	run  string
	room *room
}

// Watch начинает следить за запуском. В конце зовите Close.
func (h *Hub) Watch(run string) *Watcher {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.runs[run]
	if !ok {
		r = &room{changed: make(chan struct{})}
		h.runs[run] = r
	}
	r.watchers++
	return &Watcher{h, run, r}
}

// Changed возвращает канал, который закроется при следующем Notify. Берите его
// до чтения базы, иначе можно проспать изменение.
func (w *Watcher) Changed() <-chan struct{} {
	w.hub.mu.Lock()
	defer w.hub.mu.Unlock()
	return w.room.changed
}

func (w *Watcher) Close() {
	w.hub.mu.Lock()
	defer w.hub.mu.Unlock()
	if w.room.watchers--; w.room.watchers == 0 {
		delete(w.hub.runs, w.run)
	}
}

func (h *Hub) Notify(run string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r, ok := h.runs[run]; ok {
		close(r.changed)
		r.changed = make(chan struct{})
	}
}
