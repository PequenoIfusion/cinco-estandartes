package main

// Arena: salas de 1v1, 2v2 e 3v3 que aparecem numa lista para todos que estão ligados ao servidor.
// Cada aparelho cuida da própria vida; o servidor só guarda quem caiu e diz qual time venceu.
import (
	"encoding/json"
	"fmt"
	"time"
)

const TEMPOLUTA = 184 * time.Second // 3 minutos de luta, mais a contagem do começo

var olham = map[*Jogador]bool{} // quem está com a lista de salas aberta

func (s *Sala) nosTimes() (a, b int) {
	for _, j := range s.jog {
		if j != nil && j.time == 1 {
			a++
		} else if j != nil && j.time == 2 {
			b++
		}
	}
	return
}
func listaArena() []obj {
	L := []obj{}
	for _, s := range salas {
		if s.ar == 0 || s.jog[s.lider] == nil {
			continue
		}
		var e struct {
			Nome string `json:"nome"`
			Lvl  int    `json:"lvl"`
		}
		json.Unmarshal(s.jog[s.lider].eu, &e)
		if r := []rune(e.Nome); len(r) > 14 {
			e.Nome = string(r[:14])
		}
		a, b := s.nosTimes()
		L = append(L, obj{"cod": s.cod, "ar": s.ar, "n": a + b, "luta": s.jogando(), "nome": e.Nome, "lvl": e.Lvl, "em": s.em.Unix()})
	}
	return L
}
func avisaLista() {
	if len(olham) == 0 {
		return
	}
	o := obj{"t": "arenas", "L": listaArena()}
	for j := range olham {
		j.diz(o)
	}
}

// quem entra vai para o time com menos gente
func (s *Sala) escolheTime(j *Jogador) {
	j.time = 0
	if s.ar == 0 {
		return
	}
	a, b := s.nosTimes()
	j.time = 1
	if b < a {
		j.time = 2
	}
}

// acaba a luta quando um dos times não tem mais ninguém de pé
func (s *Sala) confere() {
	if s.luta == 0 {
		return
	}
	var v [3]int
	for _, j := range s.jog {
		if j != nil && j.dentro && j.vivo {
			v[j.time]++
		}
	}
	switch {
	case v[1] > 0 && v[2] > 0:
	case v[1] > 0:
		s.fimLuta(1)
	case v[2] > 0:
		s.fimLuta(2)
	default:
		s.fimLuta(0)
	}
}
func (s *Sala) fimLuta(venceu int) {
	s.luta = 0
	for _, j := range s.jog {
		if j != nil && j.dentro {
			j.diz(obj{"t": "afim", "v": venceu})
		}
	}
	fmt.Println(hora(), "Luta acabou na sala", s.cod, "time", venceu)
}

func (j *Jogador) trataArena(p Pedido) {
	s := j.sala
	switch p.T {
	case "arenas":
		olham[j] = true
		j.diz(obj{"t": "arenas", "L": listaArena()})
	case "acriar":
		if p.V != VERSAO {
			j.erro("versao")
			return
		}
		if len(j.eu) == 0 || p.Ar < 1 || p.Ar > 3 {
			return
		}
		j.sai()
		if n := novaSala(j); n != nil {
			n.ar, n.vagas = p.Ar, p.Ar*2
			n.entra(j)
			n.avisa()
			fmt.Println(hora(), "Arena criada:", n.cod, p.Ar, "contra", p.Ar)
		}
	case "atime":
		if s == nil || s.ar == 0 || s.jogando() {
			return
		}
		a, b := s.nosTimes()
		if j.time == 1 && b < s.ar {
			j.time = 2
		} else if j.time == 2 && a < s.ar {
			j.time = 1
		}
		s.avisa()
	case "acomecar":
		if s == nil || s.ar == 0 || s.lider != j.id {
			return
		}
		if s.jogando() {
			j.erro("esperar")
			return
		}
		if a, b := s.nosTimes(); a != s.ar || b != s.ar {
			return
		}
		T := [][2]int{}
		for _, o := range s.jog {
			if o != nil {
				o.dentro, o.vivo, o.visto = true, true, time.Now()
				T = append(T, [2]int{o.id, o.time})
			}
		}
		s.nLuta++
		s.luta = s.nLuta
		n := s.luta
		time.AfterFunc(TEMPOLUTA, func() {
			mu.Lock()
			defer mu.Unlock()
			if s.luta == n {
				s.fimLuta(0)
			}
		})
		s.avisa()
		for _, o := range s.jog {
			if o != nil {
				o.diz(obj{"t": "avai", "ar": s.ar, "T": T})
			}
		}
		fmt.Println(hora(), "Luta começou na sala", s.cod)
	case "amorri":
		if s != nil && s.luta > 0 && j.dentro && j.vivo {
			j.vivo = false
			s.confere()
		}
	}
}
