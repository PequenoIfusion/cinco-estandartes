package main

// Ao ligar, o servidor entra no próprio endereço público com dois jogadores de mentira
// e escreve no registro se a sala funciona pela internet.
import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

type cliente struct {
	c net.Conn
	r *bufio.Reader
}

func liga(u *url.URL) (*cliente, error) {
	var c net.Conn
	var err error
	if u.Scheme == "https" {
		c, err = tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", u.Host+":443", &tls.Config{ServerName: u.Host, NextProtos: []string{"http/1.1"}})
	} else {
		c, err = net.DialTimeout("tcp", u.Host, 10*time.Second)
	}
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nUser-Agent: autoteste\r\n\r\n", u.Host)
	r := bufio.NewReader(c)
	p, err := http.ReadResponse(r, nil)
	if err != nil {
		c.Close()
		return nil, err
	}
	if p.StatusCode != 101 {
		c.Close()
		return nil, fmt.Errorf("resposta %s", p.Status)
	}
	return &cliente{c, r}, nil
}

func (k *cliente) manda(s string) { // mensagens curtas do cliente vão com máscara (aqui, zero)
	b := []byte{0x81}
	if len(s) < 126 {
		b = append(b, 0x80|byte(len(s)))
	} else {
		b = append(b, 0x80|126, byte(len(s)>>8), byte(len(s)))
	}
	k.c.Write(append(append(b, 0, 0, 0, 0), s...))
}

func (k *cliente) espera(parte string) (string, error) {
	for {
		var h [2]byte
		if _, err := io.ReadFull(k.r, h[:]); err != nil {
			return "", err
		}
		n := int(h[1] & 127)
		if n == 126 {
			var e [2]byte
			if _, err := io.ReadFull(k.r, e[:]); err != nil {
				return "", err
			}
			n = int(e[0])<<8 | int(e[1])
		}
		d := make([]byte, n)
		if _, err := io.ReadFull(k.r, d); err != nil {
			return "", err
		}
		if strings.Contains(string(d), parte) {
			return string(d), nil
		}
	}
}

func testa(end string) (time.Duration, error) {
	u, err := url.Parse(end)
	if err != nil {
		return 0, err
	}
	a, err := liga(u)
	if err != nil {
		return 0, err
	}
	defer a.c.Close()
	eu := `"v":"` + VERSAO + `","eu":{"nome":"Teste","lvl":1}`
	a.manda(`{"t":"criar","i":0,"d":0,` + eu + `}`)
	s, err := a.espera(`"cod"`)
	if err != nil {
		return 0, err
	}
	m := regexp.MustCompile(`"cod":"(\w+)"`).FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("sala sem código: %s", s)
	}
	b, err := liga(u)
	if err != nil {
		return 0, err
	}
	defer b.c.Close()
	b.manda(`{"t":"entrar","cod":"` + m[1] + `",` + eu + `}`)
	if _, err = b.espera(`"cod"`); err != nil {
		return 0, err
	}
	a.manda(`{"t":"comecar"}`)
	if _, err = b.espera(`"vai"`); err != nil {
		return 0, err
	}
	ini := time.Now()
	a.manda(`*[["autoteste"]]`)
	if _, err = b.espera("autoteste"); err != nil {
		return 0, err
	}
	t := time.Since(ini)
	return t, testaArena(a, b, eu)
}

// uma luta 1v1 inteira: criar, aparecer na lista, entrar, começar e ter um vencedor
func testaArena(a, b *cliente, eu string) error {
	a.manda(`{"t":"acriar","ar":1,` + eu + `}`)
	s, err := a.espera(`"ar":1`)
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`"cod":"(\w+)"`).FindStringSubmatch(s)
	if m == nil {
		return fmt.Errorf("arena sem código: %s", s)
	}
	b.manda(`{"t":"arenas"}`)
	if _, err = b.espera(`"cod":"` + m[1]); err != nil {
		return err
	}
	b.manda(`{"t":"entrar","cod":"` + m[1] + `",` + eu + `}`)
	if _, err = b.espera(`"sala"`); err != nil {
		return err
	}
	a.manda(`{"t":"acomecar"}`)
	if _, err = b.espera(`"avai"`); err != nil {
		return err
	}
	b.manda(`{"t":"amorri"}`)
	_, err = a.espera(`"t":"afim","v":1`)
	return err
}

func autoteste() {
	end := os.Getenv("RENDER_EXTERNAL_URL")
	if end == "" {
		return
	}
	time.Sleep(40 * time.Second)
	t, err := testa(end)
	if err != nil {
		fmt.Println("AUTOTESTE falhou:", err)
		return
	}
	fmt.Println("AUTOTESTE ok: grupo e arena funcionando pela internet, mensagem em", t.Round(time.Millisecond))
}
