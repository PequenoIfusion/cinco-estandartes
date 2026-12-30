package main

// Contas do site: usuário e senha, com os personagens guardados no banco.
// Sem DATABASE_URL o jogo funciona como antes, salvando só no aparelho.
import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	VOLTAS   = 210000 // repetições do embaralhamento da senha
	MAXDADOS = 600 << 10
	FICHA    = "ce_conta"
)

type Contas struct {
	b    *Banco
	mu   sync.Mutex
	ok   bool
	tent map[string][]time.Time
	vez  chan struct{}
}

var nomeC = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

func fichaNova(n int) string { b := make([]byte, n); rand.Read(b); return hex.EncodeToString(b) }

func (c *Contas) embaralha(senha, sal string) string {
	c.vez <- struct{}{}
	defer func() { <-c.vez }()
	k, _ := pbkdf2.Key(sha256.New, senha, []byte(sal), VOLTAS, 32)
	return base64.StdEncoding.EncodeToString(k)
}

func resumo(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func diz(w http.ResponseWriter, cod int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(cod)
	json.NewEncoder(w).Encode(v)
}
func erra(w http.ResponseWriter, cod int, e string) { diz(w, cod, map[string]string{"erro": e}) }

func quem(r *http.Request) string { // a hospedagem escreve o endereço verdadeiro aqui
	if s := r.Header.Get("CF-Connecting-IP"); s != "" {
		return s
	}
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	return h
}

// conta quantas vezes a chave foi usada no período; false quando passou do limite
func (c *Contas) pode(k string, max int, t time.Duration, soma bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tent) > 20000 {
		c.tent = map[string][]time.Time{}
	}
	v := c.tent[k][:0:0]
	for _, x := range c.tent[k] {
		if time.Since(x) < t {
			v = append(v, x)
		}
	}
	if len(v) >= max {
		c.tent[k] = v
		return false
	}
	if soma {
		v = append(v, time.Now())
	}
	c.tent[k] = v
	return true
}

func (c *Contas) pronto() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ok {
		if err := c.b.prepara(); err != nil {
			fmt.Println("Contas fora do ar:", err)
			return false
		}
		c.ok = true
	}
	return true
}

// o aplicativo abre o jogo de dentro do celular: não tem endereço de site nem usa cookie, manda a ficha no pedido
func doApp(r *http.Request) bool { o := r.Header.Get("Origin"); return o == "null" || o == "file://" }

func ficha(r *http.Request) string {
	v := ""
	if doApp(r) {
		v, _ = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	} else if k, err := r.Cookie(FICHA); err == nil {
		v = k.Value
	}
	if len(v) != 64 {
		return ""
	}
	return v
}

func (c *Contas) sessao(r *http.Request) (id, nome string, err error) {
	k := ficha(r)
	if k == "" {
		return "", "", nil
	}
	L, err := c.b.Faz(`select c.id, c.nome from sessoes s join contas c on c.id = s.conta where s.ficha = $1 and s.usada > now() - interval '90 days'`, resumo(k))
	if err != nil || len(L) == 0 {
		return "", "", err
	}
	return L[0][0], L[0][1], nil
}

func (c *Contas) biscoito(w http.ResponseWriter, r *http.Request, v string, dias int) {
	http.SetCookie(w, &http.Cookie{Name: FICHA, Value: v, Path: "/", MaxAge: dias * 86400, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: os.Getenv("RENDER") != "" || r.Header.Get("X-Forwarded-Proto") == "https"})
}

func (c *Contas) comeca(w http.ResponseWriter, r *http.Request, id, nome string) {
	f := fichaNova(32)
	if _, err := c.b.Faz(`insert into sessoes (ficha, conta) values ($1, $2::text::bigint)`, resumo(f), id); err != nil {
		c.caiu(w, err)
		return
	}
	if doApp(r) {
		diz(w, 200, map[string]any{"u": nome, "f": f})
		return
	}
	c.biscoito(w, r, f, 90)
	diz(w, 200, map[string]any{"u": nome})
}

func (c *Contas) caiu(w http.ResponseWriter, err error) {
	fmt.Println("Erro nas contas:", err)
	erra(w, 503, "fora")
}

// aceita o nome escrito com maiúsculas ou minúsculas e o endereço copiado com psql '…'
func endBanco() string {
	for _, l := range os.Environ() {
		if k, v, _ := strings.Cut(l, "="); strings.EqualFold(strings.TrimSpace(k), "DATABASE_URL") {
			v = strings.TrimSpace(v)
			if i := strings.Index(strings.ToLower(v), "postgres"); i > 0 {
				v = v[i:]
			}
			v = strings.Join(strings.Fields(v), "") // quebra de linha ou espaço que veio junto na cópia
			if v = strings.Trim(v, "'\" "); v != "" {
				return v
			}
		}
	}
	return ""
}

func ligaContas(m *http.ServeMux) {
	var c *Contas
	if s := endBanco(); s != "" {
		b, err := abreBanco(s)
		if err != nil {
			l := strings.ToLower(s) // só o formato, nunca o conteúdo
			fmt.Println(err, "| tamanho", len(s), "| começa com postgresql://", strings.HasPrefix(l, "postgres://") || strings.HasPrefix(l, "postgresql://"), "| tem @", strings.Contains(s, "@"), "| tem neon.tech", strings.Contains(l, "neon.tech"), "| começa com http", strings.HasPrefix(l, "http"), "| parece chave napi_", strings.HasPrefix(l, "napi_"), "| senha escondida", strings.Contains(s, "***") || strings.Contains(s, "•"))
		} else {
			c = &Contas{b: b, tent: map[string][]time.Time{}, vez: make(chan struct{}, 2)}
			go c.pronto()
		}
	}
	if c == nil {
		fmt.Println("Contas desligadas: falta DATABASE_URL")
	}
	m.HandleFunc("/conta/estado", func(w http.ResponseWriter, r *http.Request) {
		if c == nil {
			diz(w, 200, map[string]any{"contas": false})
			return
		}
		if !c.pronto() {
			erra(w, 503, "fora")
			return
		}
		_, u, err := c.sessao(r)
		if err != nil {
			c.caiu(w, err)
			return
		}
		diz(w, 200, map[string]any{"contas": true, "u": u})
	})
	rota := func(p string, max int64, f func(http.ResponseWriter, *http.Request, *pedido)) {
		m.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			if c == nil {
				erra(w, 404, "desligado")
				return
			}
			if doApp(r) {
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
				h.Set("Vary", "Origin")
				if r.Method == "OPTIONS" {
					h.Set("Access-Control-Allow-Methods", "POST")
					h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
					h.Set("Access-Control-Max-Age", "86400")
					w.WriteHeader(204)
					return
				}
			}
			o, err := url.Parse(r.Header.Get("Origin")) // só a própria página ou o aplicativo podem mexer na conta
			if r.Method != "POST" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || err != nil || (o.Host != r.Host && !doApp(r)) {
				erra(w, 400, "pedido")
				return
			}
			var q pedido
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, max)).Decode(&q) != nil {
				erra(w, 400, "pedido")
				return
			}
			if !c.pronto() {
				erra(w, 503, "fora")
				return
			}
			f(w, r, &q)
		})
	}
	rota("/conta/criar", 4096, func(w http.ResponseWriter, r *http.Request, q *pedido) {
		if !nomeC.MatchString(q.U) {
			erra(w, 400, "nome")
			return
		}
		if n := utf8.RuneCountInString(q.S); n < 6 || n > 72 || strings.EqualFold(q.S, q.U) {
			erra(w, 400, "senha")
			return
		}
		if !c.pode("criar "+quem(r), 30, time.Hour, true) {
			erra(w, 429, "muitas")
			return
		}
		sal := fichaNova(16)
		L, err := c.b.Faz(`insert into contas (nome, chave, sal, senha) values ($1, $2, $3, $4) returning id`, q.U, strings.ToLower(q.U), sal, c.embaralha(q.S, sal))
		var e *ErroPG
		if errors.As(err, &e) && e.Cod == "23505" {
			erra(w, 409, "existe")
			return
		}
		if err != nil {
			c.caiu(w, err)
			return
		}
		fmt.Println("Conta criada")
		c.comeca(w, r, L[0][0], q.U)
	})
	rota("/conta/entrar", 4096, func(w http.ResponseWriter, r *http.Request, q *pedido) {
		k := strings.ToLower(q.U)
		if !nomeC.MatchString(q.U) || len(q.S) > 300 {
			erra(w, 401, "errado")
			return
		}
		a, b := "entrar "+quem(r)+" "+k, "conta "+k
		if !c.pode(a, 10, 15*time.Minute, true) || !c.pode(b, 60, 15*time.Minute, true) || !c.pode("ip "+quem(r), 60, 15*time.Minute, true) {
			erra(w, 429, "muitas")
			return
		}
		L, err := c.b.Faz(`select id, nome, sal, senha from contas where chave = $1`, k)
		if err != nil {
			c.caiu(w, err)
			return
		}
		sal, certa := "x", "x"
		if len(L) > 0 {
			sal, certa = L[0][2], L[0][3]
		}
		if h := c.embaralha(q.S, sal); subtle.ConstantTimeCompare([]byte(h), []byte(certa)) != 1 || len(L) == 0 {
			erra(w, 401, "errado")
			return
		}
		c.mu.Lock()
		delete(c.tent, a)
		c.mu.Unlock()
		c.comeca(w, r, L[0][0], L[0][1])
	})
	rota("/conta/sair", 4096, func(w http.ResponseWriter, r *http.Request, q *pedido) {
		if k := ficha(r); k != "" {
			if _, err := c.b.Faz(`delete from sessoes where ficha = $1`, resumo(k)); err != nil {
				c.caiu(w, err)
				return
			}
		}
		if !doApp(r) {
			c.biscoito(w, r, "", -1)
		}
		diz(w, 200, map[string]any{"ok": true})
	})
	// abrir: esta página passa a ser a dona da conta; a anterior para de salvar
	rota("/conta/abrir", 4096, func(w http.ResponseWriter, r *http.Request, q *pedido) {
		id, u, err := c.sessao(r)
		if err != nil {
			c.caiu(w, err)
			return
		}
		if id == "" || len(q.P) < 8 || len(q.P) > 64 {
			erra(w, 401, "sessao")
			return
		}
		c.b.Faz(`update sessoes set usada = now() where ficha = $1`, resumo(ficha(r)))
		L, err := c.b.Faz(`update contas c set dono = $1, k = 0 from (select id, dono from contas where id = $2::text::bigint for update) v where c.id = v.id returning c.n, c.dados, v.dono`, q.P, id)
		if err != nil || len(L) == 0 {
			c.caiu(w, err)
			return
		}
		n, _ := strconv.ParseInt(L[0][0], 10, 64)
		diz(w, 200, map[string]any{"u": u, "n": n, "d": L[0][1], "antes": L[0][2]})
	})
	rota("/conta/salvar", 2*MAXDADOS, func(w http.ResponseWriter, r *http.Request, q *pedido) {
		if len(q.D) > MAXDADOS || !strings.HasPrefix(q.D, "{") || !json.Valid([]byte(q.D)) || strings.Contains(q.D, `\u0000`) {
			erra(w, 400, "dados")
			return
		}
		id, _, err := c.sessao(r)
		if err != nil {
			c.caiu(w, err)
			return
		}
		if id == "" {
			erra(w, 401, "sessao")
			return
		}
		L, err := c.b.Faz(`update contas set dados = $1, n = n + 1, k = $2::text::bigint, salvo = now() where id = $3::text::bigint and dono = $4 and k < $2::text::bigint returning n`, q.D, strconv.FormatInt(q.K, 10), id, q.P)
		if err != nil {
			c.caiu(w, err)
			return
		}
		if len(L) == 0 { // chegou atrasado, ou a conta foi aberta em outro lugar
			L, err = c.b.Faz(`select n from contas where id = $1::text::bigint and dono = $2`, id, q.P)
			if err != nil {
				c.caiu(w, err)
				return
			}
			if len(L) == 0 {
				erra(w, 409, "outro")
				return
			}
		}
		n, _ := strconv.ParseInt(L[0][0], 10, 64)
		diz(w, 200, map[string]any{"n": n})
	})
}

type pedido struct {
	U string `json:"u"`
	S string `json:"s"`
	P string `json:"p"`
	K int64  `json:"k"`
	D string `json:"d"`
}
