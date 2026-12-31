package main

// Servidor online de Cinco Estandartes: entrega o jogo no navegador, junta até 3 jogadores por sala
// e repassa as mensagens entre eles. A hospedagem diz a porta pela variável PORT.
import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	PORTA  = "8765"
	VERSAO = "5.4"
	VAGAS  = 3 // no modo Grupo; na arena depende do tipo da sala
	MAXJOG = 6
	LETRAS = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // sem I, O, 0 e 1, que se confundem
)

//go:embed jogo.zip
var pacote []byte

//go:embed musica.zip
var musica []byte

type Jogador struct {
	id     int
	c      *Conexao
	eu     json.RawMessage
	dentro bool
	visto  time.Time
	sala   *Sala
	erros  int
	time   int  // na arena: 1 azul, 2 vermelho
	vivo   bool // na arena: ainda de pé nesta luta
}
type Sala struct {
	cod        string
	i, d       int
	lider, sim int
	jog        [MAXJOG + 1]*Jogador
	vagas      int
	ar         int // 0: grupo de masmorra; 1, 2 ou 3: arena de 1v1, 2v2 ou 3v3
	luta       int // número da luta em andamento; 0: nenhuma
	nLuta      int
	em         time.Time
}

var (
	mu    sync.Mutex
	salas = map[string]*Sala{}
)

func sorteia(n int) string {
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(LETRAS))))
		if err != nil {
			panic(err)
		}
		b[i] = LETRAS[k.Int64()]
	}
	return string(b)
}

type obj = map[string]any

func (j *Jogador) diz(o obj)     { b, _ := json.Marshal(o); j.c.Manda(b) }
func (j *Jogador) erro(m string) { j.diz(obj{"t": "erro", "m": m}) }
func (s *Sala) avisa() {
	L := []obj{}
	for _, j := range s.jog {
		if j != nil {
			L = append(L, obj{"id": j.id, "eu": j.eu, "dentro": j.dentro, "time": j.time})
		}
	}
	for _, j := range s.jog {
		if j != nil {
			j.diz(obj{"t": "sala", "cod": s.cod, "i": s.i, "d": s.d, "lider": s.lider, "sim": s.sim, "eu": j.id, "jog": L, "ar": s.ar})
		}
	}
	if s.ar > 0 {
		avisaLista()
	}
}
func (s *Sala) jogando() bool {
	for _, j := range s.jog {
		if j != nil && j.dentro {
			return true
		}
	}
	return false
}

// escolhe quem cuida dos monstros: o atual, se ainda está na masmorra e respondendo; senão, o próximo
func (s *Sala) acerta() {
	if s.jog[s.lider] == nil {
		for _, j := range s.jog {
			if j != nil {
				s.lider = j.id
				break
			}
		}
	}
	bom := func(j *Jogador) bool { return j != nil && j.dentro && time.Since(j.visto) < 3*time.Second }
	if bom(s.jog[s.sim]) {
		return
	}
	for _, j := range s.jog {
		if bom(j) {
			s.sim = j.id
			return
		}
	}
	for _, j := range s.jog { // ninguém respondendo: fica com alguém que esteja dentro
		if j != nil && j.dentro {
			s.sim = j.id
			return
		}
	}
}
func (j *Jogador) sai() {
	s := j.sala
	if s == nil {
		return
	}
	s.jog[j.id], j.sala, j.dentro = nil, nil, false
	for _, o := range s.jog {
		if o != nil {
			s.acerta()
			s.confere()
			s.avisa()
			return
		}
	}
	s.luta = 0
	delete(salas, s.cod)
	if s.ar > 0 {
		avisaLista()
	}
}

// sala nova e vazia; nil se o servidor já tem salas demais
func novaSala(j *Jogador) *Sala {
	if len(salas) >= 200 {
		j.erro("cheia")
		return nil
	}
	cod := sorteia(4)
	for salas[cod] != nil {
		cod = sorteia(4)
	}
	n := &Sala{cod: cod, lider: 1, sim: 1, vagas: VAGAS, em: time.Now()}
	salas[cod] = n
	return n
}
func (s *Sala) entra(j *Jogador) bool {
	for k := 1; k <= s.vagas; k++ {
		if s.jog[k] == nil {
			s.escolheTime(j)
			delete(olham, j)
			j.id, j.sala, s.jog[k] = k, s, j
			return true
		}
	}
	return false
}

type Pedido struct {
	T   string          `json:"t"`
	V   string          `json:"v"`
	Cod string          `json:"cod"`
	I   int             `json:"i"`
	D   int             `json:"d"`
	Lv  int             `json:"lv"`
	Ar  int             `json:"ar"`
	Eu  json.RawMessage `json:"eu"`
}

func (j *Jogador) trata(m []byte) {
	mu.Lock()
	defer mu.Unlock()
	j.visto = time.Now()
	s := j.sala
	if len(m) > 0 && m[0] == '*' { // recado do jogo: vai igual para os outros, com o número de quem mandou
		if s != nil && j.dentro {
			m[0] = byte('0' + j.id)
			for _, o := range s.jog {
				if o != nil && o != j && o.dentro {
					o.c.Manda(m)
				}
			}
		}
		return
	}
	var p Pedido
	if json.Unmarshal(m, &p) != nil || len(p.Eu) > 4096 {
		return
	}
	if len(p.Eu) > 0 {
		j.eu = p.Eu
	}
	if p.I < 0 || p.I > 99 || p.D < 0 || p.D > 9 {
		return
	}
	switch p.T {
	case "arenas", "acriar", "atime", "acomecar", "amorri":
		j.trataArena(p)
	case "criar", "entrar":
		if p.V != VERSAO {
			j.erro("versao")
			return
		}
		if len(j.eu) == 0 {
			return
		}
		if p.T == "entrar" {
			o := salas[strings.ToUpper(p.Cod)]
			switch {
			case o == nil:
				j.erros++
				j.erro("codigo")
			case o == s:
				o.avisa()
			case o.jogando():
				j.erro("jogando")
			default:
				cheia := true
				for _, q := range o.jog[1 : o.vagas+1] {
					cheia = cheia && q != nil
				}
				if cheia {
					j.erro("cheia")
					return
				}
				j.sai()
				o.entra(j)
				o.avisa()
				fmt.Println(hora(), "Entrou um jogador na sala", o.cod)
			}
			return
		}
		j.sai()
		n := novaSala(j)
		if n == nil {
			return
		}
		n.i, n.d = p.I, p.D
		n.entra(j)
		n.avisa()
		fmt.Println(hora(), "Sala criada:", n.cod)
	case "eu":
		if s != nil {
			s.avisa()
		}
	case "masm":
		if s != nil && s.ar == 0 && s.lider == j.id && !s.jogando() {
			s.i, s.d = p.I, p.D
			s.avisa()
		}
	case "comecar":
		if s == nil || s.ar > 0 || s.lider != j.id {
			return
		}
		if s.jogando() {
			j.erro("esperar")
			return
		}
		s.sim = j.id
		L := []int{}
		for _, o := range s.jog {
			if o != nil {
				o.dentro, o.visto = true, time.Now()
				L = append(L, o.id)
			}
		}
		s.avisa()
		mapa := sorteia(6)
		for _, o := range s.jog {
			if o != nil {
				o.diz(obj{"t": "vai", "i": s.i, "d": s.d, "mapa": mapa, "ids": L, "lv": min(max(p.Lv, 1), 999)})
			}
		}
		fmt.Println(hora(), "Partida começou na sala", s.cod, "com", len(L), "jogador(es)")
	case "saiu":
		if s != nil && j.dentro {
			j.dentro = false
			s.acerta()
			s.confere()
			s.avisa()
		}
	case "sumiu": // alguém notou que quem cuida dos monstros parou de responder
		if s != nil {
			a := s.sim
			s.acerta()
			if a != s.sim {
				s.avisa()
			}
		}
	case "sair":
		j.sai()
		j.diz(obj{"t": "fora"})
	}
}

func hora() string { return time.Now().Format("15:04") }

// arquivos do jogo já comprimidos e com etiqueta: quem volta ao site não baixa tudo de novo
type Arquivo struct {
	cru, zip   []byte
	tipo, etag string
}

func prepara() map[string]Arquivo {
	A := map[string]Arquivo{}
	T := map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".json": "application/json", ".png": "image/png", ".webp": "image/webp", ".gif": "image/gif", ".css": "text/css; charset=utf-8"}
	var F []*zip.File
	for _, b := range [][]byte{pacote, musica} {
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			panic(err)
		}
		F = append(F, z.File...)
	}
	for _, f := range F {
		p := f.Name
		if strings.HasSuffix(p, "/") {
			continue
		}
		r, err := f.Open()
		if err != nil {
			panic(err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			panic(err)
		}
		e := path.Ext(p)
		a := Arquivo{cru: b, tipo: T[e], etag: fmt.Sprintf("\"%x\"", sha256.Sum256(b))[:18] + "\""}
		if a.tipo == "" {
			a.tipo = "application/octet-stream"
		}
		if e == ".js" || e == ".html" || e == ".json" {
			var z bytes.Buffer
			g, _ := gzip.NewWriterLevel(&z, 6)
			g.Write(b)
			g.Close()
			a.zip = z.Bytes()
		}
		A["/"+p] = a
	}
	A["/"] = A["/index.html"]
	return A
}

const MAXLIG = 300 // ligações ao mesmo tempo

var ligados atomic.Int32

func main() {
	porta := os.Getenv("PORT")
	if porta == "" {
		porta = PORTA
	}
	A := prepara()
	m := http.NewServeMux()
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		a, ok := A[r.URL.Path]
		if !ok || (r.Method != "GET" && r.Method != "HEAD") {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", a.etag)
		h.Set("Vary", "Accept-Encoding")
		h.Set("X-Content-Type-Options", "nosniff")
		if strings.Contains(r.Header.Get("If-None-Match"), strings.Trim(a.etag, "\"")) {
			w.WriteHeader(304)
			return
		}
		h.Set("Content-Type", a.tipo)
		b := a.cru
		if a.zip != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h.Set("Content-Encoding", "gzip")
			b = a.zip
		}
		h.Set("Content-Length", fmt.Sprint(len(b)))
		if r.Method == "GET" {
			w.Write(b)
		}
	})
	m.HandleFunc("/ola", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, `{"jogo":"cinco-estandartes","v":"%s"}`, VERSAO)
	})
	m.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if ligados.Add(1) > MAXLIG {
			ligados.Add(-1)
			http.Error(w, "cheio", 503)
			return
		}
		defer ligados.Add(-1)
		c, err := aceita(w, r)
		if err != nil {
			fmt.Println("ligação recusada:", err)
			return
		}
		fmt.Println("jogador ligado, total", ligados.Load())
		defer func() { fmt.Println("jogador saiu, total", ligados.Load()-1) }()
		j := &Jogador{c: c, visto: time.Now()}
		defer func() { c.Fecha(); mu.Lock(); delete(olham, j); j.sai(); mu.Unlock() }()
		ini, n := time.Now(), 0
		for {
			b, err := c.Le()
			if err != nil {
				return
			}
			if n++; time.Since(ini) > 10*time.Second { // o jogo manda umas 15 mensagens por segundo; muito acima disso é abuso
				ini, n = time.Now(), 0
			} else if n > 1500 {
				return
			}
			j.trata(b)
			if j.erros > 25 { // tentando adivinhar códigos de sala
				return
			}
		}
	})
	fmt.Println("Cinco Estandartes online, versão", VERSAO, "na porta", porta)
	ligaContas(m)
	go autoteste()
	srv := &http.Server{Addr: ":" + porta, Handler: m, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	fmt.Println(srv.ListenAndServe())
	os.Exit(1)
}
