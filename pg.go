package main

// Cliente mínimo de PostgreSQL, só com a biblioteca padrão: uma ligação, consultas com parâmetros em texto.
import (
	"bufio"
	"crypto/hmac"
	"crypto/md5"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Banco struct {
	end   *url.URL
	mu    sync.Mutex
	c     net.Conn
	r     *bufio.Reader
	usado time.Time
}

type ErroPG struct{ Cod, Msg string }

func (e *ErroPG) Error() string { return e.Cod + " " + e.Msg }

func abreBanco(s string) (*Banco, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.User == nil || u.Hostname() == "" {
		return nil, errors.New("DATABASE_URL não é um endereço de PostgreSQL") // sem mostrar o conteúdo, que tem senha
	}
	return &Banco{end: u}, nil
}

func (b *Banco) manda(t byte, d []byte) error {
	m := []byte{}
	if t != 0 {
		m = append(m, t)
	}
	m = binary.BigEndian.AppendUint32(m, uint32(len(d)+4))
	_, err := b.c.Write(append(m, d...))
	return err
}

func (b *Banco) le() (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(b.r, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(h[1:])) - 4
	if n < 0 || n > 64<<20 {
		return 0, nil, errors.New("mensagem inválida do banco")
	}
	d := make([]byte, n)
	_, err := io.ReadFull(b.r, d)
	return h[0], d, err
}

func erroPG(d []byte) *ErroPG {
	e := &ErroPG{}
	for _, p := range strings.Split(string(d), "\x00") {
		if len(p) > 1 && p[0] == 'C' {
			e.Cod = p[1:]
		}
		if len(p) > 1 && p[0] == 'M' {
			e.Msg = p[1:]
		}
	}
	return e
}

func (b *Banco) fecha() {
	if b.c != nil {
		b.c.Close()
		b.c = nil
	}
}

func (b *Banco) liga() error {
	b.fecha()
	host, porta := b.end.Hostname(), b.end.Port()
	if porta == "" {
		porta = "5432"
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, porta), 10*time.Second)
	if err != nil {
		return errors.New("o banco não respondeu")
	}
	c.SetDeadline(time.Now().Add(20 * time.Second))
	if b.end.Query().Get("sslmode") != "disable" {
		c.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47})
		var r [1]byte
		if _, err = io.ReadFull(c, r[:]); err != nil || r[0] != 'S' {
			c.Close()
			return errors.New("o banco não aceitou ligação segura")
		}
		t := tls.Client(c, &tls.Config{ServerName: host})
		if err = t.Handshake(); err != nil {
			c.Close()
			return err
		}
		c = t
	}
	b.c, b.r = c, bufio.NewReader(c)
	if err = b.entra(); err != nil {
		b.fecha()
	}
	return err
}

func hm(k []byte, s string) []byte {
	h := hmac.New(sha256.New, k)
	h.Write([]byte(s))
	return h.Sum(nil)
}

func (b *Banco) entra() error {
	us := b.end.User.Username()
	se, _ := b.end.User.Password()
	db := strings.TrimPrefix(b.end.Path, "/")
	if db == "" {
		db = us
	}
	b.manda(0, []byte("\x00\x03\x00\x00user\x00"+us+"\x00database\x00"+db+"\x00client_encoding\x00UTF8\x00\x00"))
	var nonce, base string
	var chave []byte
	for {
		t, d, err := b.le()
		if err != nil {
			return err
		}
		switch t {
		case 'E':
			return erroPG(d)
		case 'Z':
			return nil
		case 'R':
			if len(d) < 4 {
				return errors.New("resposta inválida do banco")
			}
			switch binary.BigEndian.Uint32(d) {
			case 0:
			case 3:
				b.manda('p', []byte(se+"\x00"))
			case 5:
				a := md5.Sum([]byte(se + us))
				f := md5.Sum(append([]byte(hex.EncodeToString(a[:])), d[4:]...))
				b.manda('p', []byte("md5"+hex.EncodeToString(f[:])+"\x00"))
			case 10:
				x := make([]byte, 18)
				rand.Read(x)
				nonce = base64.StdEncoding.EncodeToString(x)
				base = "n=,r=" + nonce
				m := "n,," + base
				p := append([]byte("SCRAM-SHA-256\x00"), binary.BigEndian.AppendUint32(nil, uint32(len(m)))...)
				b.manda('p', append(p, m...))
			case 11:
				sm := string(d[4:])
				v := map[byte]string{}
				for _, p := range strings.Split(sm, ",") {
					if len(p) > 2 {
						v[p[0]] = p[2:]
					}
				}
				sal, _ := base64.StdEncoding.DecodeString(v['s'])
				it, _ := strconv.Atoi(v['i'])
				if !strings.HasPrefix(v['r'], nonce) || it < 1 || it > 1000000 || len(sal) == 0 {
					return errors.New("resposta inválida do banco")
				}
				sp, err := pbkdf2.Key(sha256.New, se, sal, it, 32)
				if err != nil {
					return err
				}
				ck := hm(sp, "Client Key")
				sk := sha256.Sum256(ck)
				semP := "c=biws,r=" + v['r']
				msg := base + "," + sm + "," + semP
				as := hm(sk[:], msg)
				for i := range ck {
					ck[i] ^= as[i]
				}
				chave = hm(hm(sp, "Server Key"), msg)
				b.manda('p', []byte(semP+",p="+base64.StdEncoding.EncodeToString(ck)))
			case 12:
				if string(d[4:]) != "v="+base64.StdEncoding.EncodeToString(chave) {
					return errors.New("o banco não provou a identidade")
				}
			default:
				return errors.New("tipo de entrada do banco não suportado")
			}
		}
	}
}

// Faz roda uma consulta com $1, $2… e devolve as linhas em texto.
func (b *Banco) Faz(sql string, p ...string) ([][]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for vez := 0; ; vez++ {
		if b.c == nil || time.Since(b.usado) > 45*time.Second { // o banco grátis dorme e derruba ligações paradas
			if err := b.liga(); err != nil {
				return nil, err
			}
		}
		b.c.SetDeadline(time.Now().Add(20 * time.Second))
		L, leu, err := b.roda(sql, p)
		b.usado = time.Now()
		var e *ErroPG
		if err == nil || errors.As(err, &e) && leu {
			return L, err
		}
		b.fecha()
		if leu || vez > 0 {
			return nil, err
		}
	}
}

func (b *Banco) roda(sql string, p []string) (L [][]string, leu bool, err error) {
	var m []byte
	poe := func(t byte, d []byte) {
		m = append(m, t)
		m = binary.BigEndian.AppendUint32(m, uint32(len(d)+4))
		m = append(m, d...)
	}
	poe('P', []byte("\x00"+sql+"\x00\x00\x00"))
	x := []byte{0, 0, 0, 0}
	x = binary.BigEndian.AppendUint16(x, uint16(len(p)))
	for _, v := range p {
		x = binary.BigEndian.AppendUint32(x, uint32(len(v)))
		x = append(x, v...)
	}
	poe('B', append(x, 0, 0))
	poe('E', []byte{0, 0, 0, 0, 0})
	poe('S', nil)
	if _, err = b.c.Write(m); err != nil {
		return nil, false, err
	}
	var falha error
	for {
		t, d, err := b.le()
		if err != nil {
			return nil, leu, err
		}
		leu = true
		switch t {
		case 'E':
			falha = erroPG(d)
		case 'D':
			n := int(binary.BigEndian.Uint16(d))
			d = d[2:]
			l := make([]string, n)
			for i := range l {
				k := int(int32(binary.BigEndian.Uint32(d)))
				d = d[4:]
				if k >= 0 {
					l[i] = string(d[:k])
					d = d[k:]
				}
			}
			L = append(L, l)
		case 'Z':
			return L, true, falha
		}
	}
}

func (b *Banco) prepara() error {
	for _, s := range []string{
		`create table if not exists contas (id bigserial primary key, nome text not null, chave text not null unique, sal text not null, senha text not null, criada timestamptz not null default now(), n bigint not null default 0, k bigint not null default 0, dono text not null default '', dados text not null default '', salvo timestamptz)`,
		`create table if not exists sessoes (ficha text primary key, conta bigint not null references contas(id) on delete cascade, usada timestamptz not null default now())`,
		`delete from sessoes where usada < now() - interval '90 days'`,
	} {
		if _, err := b.Faz(s); err != nil {
			return err
		}
	}
	L, err := b.Faz(`select count(*), $1::text from contas`, "ação")
	if err == nil {
		if L[0][1] != "ação" {
			return errors.New("o banco trocou os acentos")
		}
		fmt.Println("Contas ligadas:", L[0][0])
	}
	return err
}
