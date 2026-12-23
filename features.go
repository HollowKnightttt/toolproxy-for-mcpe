package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sandertv/gophertunnel/minecraft/nbt"
	"github.com/sandertv/gophertunnel/minecraft/protocol"
	"github.com/sandertv/gophertunnel/minecraft/protocol/packet"
)

const defaultWatermark = "§bToolProxy"

// ---- xray ----

// hidden maps the network ID of each block xray hides to that of glass. Glass
// is see-through but still solid, so you do not fall through the world.
var hidden = func() map[uint32]uint32 {
	glass := blockHash("glass", map[string]any{})
	m := map[uint32]uint32{}
	for _, name := range []string{"stone", "granite", "diorite", "andesite", "tuff", "dirt", "grass_block", "gravel", "netherrack"} {
		m[blockHash(name, map[string]any{})] = glass
	}
	for _, axis := range []string{"x", "y", "z"} {
		m[blockHash("deepslate", map[string]any{"pillar_axis": axis})] = glass
	}
	return m
}()

// blockHash is the network ID of a block on servers that use hashed IDs: the
// FNV-1a hash of its name and states as little-endian NBT.
func blockHash(name string, states map[string]any) uint32 {
	b, err := nbt.MarshalEncoding(struct {
		Name   string         `nbt:"name"`
		States map[string]any `nbt:"states"`
	}{"minecraft:" + name, states}, nbt.LittleEndian)
	if err != nil {
		panic(err)
	}
	h := fnv.New32a()
	_, _ = h.Write(b)
	return h.Sum32()
}

// swapSubChunks replaces block IDs in the palettes of the first n sub chunks of
// data. Everything after them (biomes, block entities) is copied unchanged.
// Data in an unexpected format is returned as it was.
func swapSubChunks(data []byte, n int, swap map[uint32]uint32) []byte {
	out := make([]byte, 0, len(data))
	i := 0
	for ; n > 0; n-- {
		if i >= len(data) {
			return data
		}
		header, storages := 1, 1
		switch data[i] {
		case 1:
		case 8, 9:
			header = int(data[i]) - 6 // version, count and, in 9, the Y index
			if i+header > len(data) {
				return data
			}
			storages = int(data[i+1])
		default:
			return data
		}
		out = append(out, data[i:i+header]...)
		i += header
		for ; storages > 0; storages-- {
			if i >= len(data) {
				return data
			}
			size, words := int(data[i]>>1), 0
			switch size {
			case 0:
			case 1, 2, 3, 4, 5, 6, 8, 16:
				perWord := 32 / size
				words = (4096 + perWord - 1) / perWord
			default:
				return data
			}
			end := i + 1 + words*4
			if end > len(data) {
				return data
			}
			out = append(out, data[i:end]...)
			i = end
			count := int64(1) // a single-block storage has no length
			if size != 0 {
				v, l := binary.Varint(data[i:])
				if l <= 0 || v < 1 || v > 4096 {
					return data
				}
				count = v
				out = append(out, data[i:i+l]...)
				i += l
			}
			for ; count > 0; count-- {
				v, l := binary.Varint(data[i:])
				if l <= 0 {
					return data
				}
				i += l
				id := uint32(int32(v))
				if to, ok := swap[id]; ok {
					id = to
				}
				out = binary.AppendVarint(out, int64(int32(id)))
			}
		}
	}
	return append(out, data[i:]...)
}

// swapPayload rewrites a sub chunk entry's payload. It is a []byte in some
// gophertunnel versions and an Optional in newer ones, so handle both.
func swapPayload(field any) {
	switch f := field.(type) {
	case *[]byte:
		*f = swapSubChunks(*f, 1, hidden)
	case *protocol.Optional[[]byte]:
		if b, ok := f.Value(); ok {
			*f = protocol.Option(swapSubChunks(b, 1, hidden))
		}
	}
}

// The caller holds e.mu.
func (e *Editor) xrayCommand(args []string) error {
	if len(args) != 1 || (args[0] != "on" && args[0] != "off") {
		return errors.New("usage: xray on|off")
	}
	on := args[0] == "on"
	if on && e.server != nil && !e.server.GameData().UseBlockNetworkIDHashes {
		return errors.New("xray cannot work on this server (it does not use hashed block IDs)")
	}
	e.xray = on
	if e.client != nil {
		_ = e.nightVision(on) // fails harmlessly if you already left
	}
	fmt.Println("leave and rejoin to update the blocks")
	return nil
}

// nightVision lights up caves on the player's own client. The caller holds e.mu.
func (e *Editor) nightVision(on bool) error {
	pk := &packet.MobEffect{
		EntityRuntimeID: e.server.GameData().EntityRuntimeID,
		Operation:       packet.MobEffectRemove,
		EffectType:      16, // Night Vision
	}
	if on {
		pk.Operation = packet.MobEffectAdd
		pk.Duration = 20 * 60 * 60 * 10 // 10 hours in ticks
	}
	return e.client.WritePacket(pk)
}

// ---- fly ----

// mayFly reports whether the server itself lets the player fly.
func mayFly(d protocol.AbilityData) bool {
	for _, l := range d.Layers {
		if l.Abilities&protocol.AbilityMayFly != 0 && l.Values&protocol.AbilityMayFly != 0 {
			return true
		}
	}
	return false
}

// withFly returns a copy of the server's abilities with flight switched on.
// The caller holds e.mu.
func (e *Editor) withFly(d protocol.AbilityData) protocol.AbilityData {
	allowed := mayFly(d)
	d.Layers = slices.Clone(d.Layers)
	for i := range d.Layers {
		l := &d.Layers[i]
		if l.Type != protocol.AbilityLayerTypeBase && l.Abilities&protocol.AbilityMayFly == 0 {
			continue
		}
		l.Abilities |= protocol.AbilityMayFly | protocol.AbilityFlying | protocol.AbilityFlySpeed
		l.Values |= protocol.AbilityMayFly
		if !allowed {
			l.Values &^= protocol.AbilityFlying
			if e.flying {
				l.Values |= protocol.AbilityFlying
			}
		}
		l.FlySpeed = protocol.AbilityBaseFlySpeed * float32(e.fly)
	}
	return d
}

// sendAbilities updates the player's client. The caller holds e.mu.
func (e *Editor) sendAbilities() error {
	if e.client == nil || e.abilities == nil {
		return nil // applied when the server next sends abilities
	}
	d := *e.abilities
	if e.fly > 0 {
		d = e.withFly(d)
	}
	return e.client.WritePacket(&packet.UpdateAbilities{AbilityData: d})
}

// The caller holds e.mu.
func (e *Editor) flyCommand(args []string) error {
	usage := errors.New("usage: fly on [speed 1-10] | fly off")
	switch {
	case len(args) == 1 && args[0] == "off":
		e.fly, e.flying = 0, false
	case (len(args) == 1 || len(args) == 2) && args[0] == "on":
		speed := 1
		if len(args) == 2 {
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 1 || n > 10 {
				return usage
			}
			speed = n
		}
		e.fly = speed
		fmt.Println("double-tap jump to fly")
	default:
		return usage
	}
	return e.sendAbilities()
}

// ---- watermark ----

// The caller holds e.mu.
func (e *Editor) watermarkCommand(args []string) error {
	switch text := strings.Join(args, " "); text {
	case "":
		return errors.New("usage: watermark on | off | <text>")
	case "on":
		e.watermark = defaultWatermark
	case "off":
		e.watermark = ""
	default:
		e.watermark = text
	}
	return nil
}

// showWatermark keeps the text above the hotbar, where it fades unless resent.
func (e *Editor) showWatermark() {
	for range time.Tick(time.Second) {
		e.mu.Lock()
		if e.client != nil && e.watermark != "" {
			_ = e.client.WritePacket(&packet.SetTitle{
				ActionType:     packet.TitleActionSetActionBar,
				Text:           e.watermark,
				RemainDuration: 40, // ticks
			})
		}
		e.mu.Unlock()
	}
}

// ---- packet hooks ----

// fromServer changes a server packet before the player's client gets it.
func (e *Editor) fromServer(pk packet.Packet) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch p := pk.(type) {
	case *packet.UpdateAbilities:
		id := p.AbilityData.EntityUniqueID
		if id != 0 && id != e.server.GameData().EntityUniqueID {
			return // another player
		}
		saved := p.AbilityData
		saved.Layers = slices.Clone(saved.Layers)
		e.abilities = &saved
		if e.fly > 0 {
			p.AbilityData = e.withFly(saved)
		}
	case *packet.LevelChunk:
		// Huge counts mean the blocks follow later in SubChunk packets.
		if e.xray && !p.CacheEnabled && p.SubChunkCount <= 64 {
			p.RawPayload = swapSubChunks(p.RawPayload, int(p.SubChunkCount), hidden)
		}
	case *packet.SubChunk:
		if e.xray && !p.CacheEnabled {
			for i := range p.SubChunkEntries {
				swapPayload(&p.SubChunkEntries[i].RawPayload)
			}
		}
	case *packet.UpdateBlock:
		if to, ok := hidden[p.NewBlockRuntimeID]; ok && e.xray {
			p.NewBlockRuntimeID = to
		}
	}
}

// fromClient reports whether the proxy handled a client packet itself, so that
// it must not be forwarded.
func (e *Editor) fromClient(pk packet.Packet) bool {
	p, ok := pk.(*packet.RequestAbility)
	if !ok || p.Ability != int32(bits.TrailingZeros32(protocol.AbilityFlying)) {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fly == 0 || e.abilities == nil || mayFly(*e.abilities) {
		return false // the server handles flight
	}
	e.flying, _ = p.Value.(bool)
	_ = e.sendAbilities()
	return true
}
