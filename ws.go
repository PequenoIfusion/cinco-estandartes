package main

// WebSocket mínimo (RFC 6455), só com a biblioteca padrão.
import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxMsg = 256 << 10

type Conexao struct {
	c     net.Conn
	r     *bufio.Reader
	sai   chan []byte
	fecha sync.Once
	fim   chan struct{}
}

func aceita(w http.ResponseWriter, r *http.Request) (*Conexao, error) {
	k := r.Header.Get("Sec-WebSocket-Key")
	if k == "" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "esperava WebSocket", 400)
		return nil, errors.New("sem upgrade")
	}
	h, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "erro", 500)
		return nil, errors.New("sem hijack")
	}
	c, rw, err := h.Hijack()
	if err != nil {
		return nil, err
	}
	s := sha1.Sum([]byte(k + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	c.SetDeadline(time.Time{})
	if _, err = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+base64.StdEncoding.EncodeToString(s[:])+"\r\n\r\n"); err != nil {
		c.Close()
		return nil, err
	}
	if t, ok := c.(*net.TCPConn); ok {
		t.SetNoDelay(true)
	}
	x := &Conexao{c: c, r: rw.Reader, sai: make(chan []byte, 512), fim: make(chan struct{})}
	go x.escreve()
	return x, nil
}

func (x *Conexao) Fecha() { x.fecha.Do(func() { close(x.fim); x.c.Close() }) }

func quadro(op byte, d []byte) []byte {
	n := len(d)
	b := []byte{0x80 | op}
	switch {
	case n < 126:
		b = append(b, byte(n))
	case n < 65536:
		b = append(b, 126, byte(n>>8), byte(n))
	default:
		b = append(b, 127)
		b = binary.BigEndian.AppendUint64(b, uint64(n))
	}
	return append(b, d...)
}

// Manda nunca trava: quem não consegue receber a tempo é desligado.
func (x *Conexao) Manda(d []byte) { x.poe(quadro(1, d)) }
func (x *Conexao) poe(q []byte) {
	select {
	case x.sai <- q:
	default:
		x.Fecha()
	}
}
func (x *Conexao) escreve() {
	for {
		select {
		case q := <-x.sai:
			x.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := x.c.Write(q); err != nil {
				x.Fecha()
				return
			}
		case <-x.fim:
			return
		}
	}
}

func (x *Conexao) Le() ([]byte, error) {
	var tudo []byte
	for {
		x.c.SetReadDeadline(time.Now().Add(120 * time.Second))
		var h [2]byte
		if _, err := io.ReadFull(x.r, h[:]); err != nil {
			return nil, err
		}
		op, n := h[0]&15, uint64(h[1]&127)
		if h[1]&128 == 0 {
			return nil, errors.New("sem máscara")
		}
		if n == 126 {
			var b [2]byte
			if _, err := io.ReadFull(x.r, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		} else if n == 127 {
			var b [8]byte
			if _, err := io.ReadFull(x.r, b[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > maxMsg || uint64(len(tudo))+n > maxMsg {
			return nil, errors.New("mensagem grande demais")
		}
		var m [4]byte
		if _, err := io.ReadFull(x.r, m[:]); err != nil {
			return nil, err
		}
		d := make([]byte, n)
		if _, err := io.ReadFull(x.r, d); err != nil {
			return nil, err
		}
		for i := range d {
			d[i] ^= m[i&3]
		}
		switch op {
		case 8:
			return nil, io.EOF
		case 9:
			x.poe(quadro(10, d))
		case 10:
		case 0, 1, 2:
			tudo = append(tudo, d...)
			if h[0]&128 != 0 {
				return tudo, nil
			}
		default:
			return nil, errors.New("quadro desconhecido")
		}
	}
}
