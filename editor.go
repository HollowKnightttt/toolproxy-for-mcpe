package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sandertv/gophertunnel/minecraft"
	"github.com/sandertv/gophertunnel/minecraft/nbt"
	"github.com/sandertv/gophertunnel/minecraft/protocol"
	"github.com/sandertv/gophertunnel/minecraft/protocol/packet"
)

// entry is one captured NBT tree and how to send it back.
type entry struct {
	data     map[string]any
	toPacket func(map[string]any) packet.Packet
}

type Editor struct {
	mu             sync.Mutex
	entries        map[string]*entry
	client, server *minecraft.Conn

	// Settings, kept when you rejoin.
	xray      bool
	fly       int // speed multiplier, 0 is off
	watermark string
	// Per connection.
	abilities *protocol.AbilityData // as the server last sent them
	flying    bool
}

func newEditor() *Editor {
	return &Editor{entries: map[string]*entry{}, watermark: defaultWatermark}
}

func (e *Editor) attach(client, server *minecraft.Conn) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.client, e.server = client, server
	e.entries = map[string]*entry{}
	e.abilities, e.flying = nil, false
	if e.xray {
		if server.GameData().UseBlockNetworkIDHashes {
			_ = e.nightVision(true)
		} else {
			fmt.Println("xray cannot work on this server (it does not use hashed block IDs)")
		}
	}
}

// clone deep-copies an NBT compound so edits never touch live packets.
func clone(m map[string]any) (map[string]any, error) {
	b, err := nbt.Marshal(m)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, nbt.Unmarshal(b, &out)
}

func (e *Editor) store(id string, data map[string]any, f func(map[string]any) packet.Packet) {
	c, err := clone(data)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil || (len(c) == 0 && !strings.HasPrefix(id, "item:")) {
		delete(e.entries, id)
		return
	}
	e.entries[id] = &entry{c, f}
}

// capture records block entity and inventory item NBT sent by the server.
func (e *Editor) capture(pk packet.Packet) {
	switch p := pk.(type) {
	case *packet.BlockActorData:
		base := *p
		id := fmt.Sprintf("block:%d,%d,%d", p.Position[0], p.Position[1], p.Position[2])
		e.store(id, p.NBTData, func(d map[string]any) packet.Packet {
			out := base
			out.NBTData = d
			return &out
		})
	case *packet.InventorySlot:
		e.item(*p)
	case *packet.MobEquipment: // sent by the client when switching slots
		if p.WindowID == 0 {
			e.item(packet.InventorySlot{Slot: uint32(p.InventorySlot), NewItem: p.NewItem})
		}
	case *packet.InventoryContent:
		for i, it := range p.Content {
			e.item(packet.InventorySlot{
				WindowID: p.WindowID, Slot: uint32(i), NewItem: it,
				Container:   protocol.Option(p.Container),
				StorageItem: protocol.Option(p.StorageItem),
			})
		}
	}
}

func (e *Editor) item(base packet.InventorySlot) {
	id := fmt.Sprintf("item:%d:%d", base.WindowID, base.Slot)
	if base.NewItem.Stack.NetworkID == 0 { // empty slot
		e.mu.Lock()
		delete(e.entries, id)
		e.mu.Unlock()
		return
	}
	data := base.NewItem.Stack.NBTData
	if data == nil {
		data = map[string]any{}
	}
	e.store(id, data, func(d map[string]any) packet.Packet {
		out := base
		out.NewItem.Stack.NBTData = d
		return &out
	})
}

const help = `commands:
  list
  show <id>
  set <id> <path> <byte|short|int|long|float|double|string|compound|list> [value]
  del <id> <path>
  push <id> client|server
  enchant <hotbar 1-9> <name|number> [level]
  fastmine on [level 1-5] | fastmine off
  xray on|off
  fly on [speed 1-10] | fly off
  watermark on | off | <text>
paths use dots, e.g. display.Name or ench.0.lvl`

func (e *Editor) console() {
	fmt.Println(help)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if err := e.run(in.Text()); err != nil {
			fmt.Println("error:", err)
		}
	}
}

func (e *Editor) run(line string) error {
	f := strings.Fields(line)
	if len(f) == 0 {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if f[0] == "fastmine" {
		return e.haste(f[1:])
	}
	if f[0] == "enchant" {
		return e.enchant(f[1:])
	}
	if f[0] == "xray" {
		return e.xrayCommand(f[1:])
	}
	if f[0] == "fly" {
		return e.flyCommand(f[1:])
	}
	if f[0] == "watermark" {
		return e.watermarkCommand(f[1:])
	}
	if f[0] == "list" {
		ids := make([]string, 0, len(e.entries))
		for id := range e.entries {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		fmt.Println(strings.Join(ids, "\n"))
		return nil
	}
	if len(f) < 2 || e.entries[f[1]] == nil {
		return errors.New("unknown id or command\n" + help)
	}
	ent := e.entries[f[1]]
	switch {
	case f[0] == "show":
		b, err := json.MarshalIndent(ent.data, "", "  ")
		fmt.Println(string(b))
		return err
	case f[0] == "set" && len(f) >= 4:
		raw := strings.Join(f[4:], " ")
		v, err := parse(f[3], raw)
		if err != nil {
			return err
		}
		return edit(ent.data, strings.Split(f[2], "."), v, false)
	case f[0] == "del" && len(f) == 3:
		return edit(ent.data, strings.Split(f[2], "."), nil, true)
	case f[0] == "push" && len(f) == 3:
		conn := e.client
		if f[2] == "server" {
			conn = e.server
		} else if f[2] != "client" {
			return errors.New("target must be client or server")
		}
		d, err := clone(ent.data)
		if err != nil {
			return err
		}
		return conn.WritePacket(ent.toPacket(d))
	}
	return errors.New(help)
}

func parse(kind, s string) (any, error) {
	switch kind {
	case "byte":
		n, err := strconv.ParseUint(s, 10, 8)
		return uint8(n), err
	case "short":
		n, err := strconv.ParseInt(s, 10, 16)
		return int16(n), err
	case "int":
		n, err := strconv.ParseInt(s, 10, 32)
		return int32(n), err
	case "long":
		return strconv.ParseInt(s, 10, 64)
	case "float":
		n, err := strconv.ParseFloat(s, 32)
		return float32(n), err
	case "double":
		return strconv.ParseFloat(s, 64)
	case "string":
		return s, nil
	case "compound":
		return map[string]any{}, nil
	case "list":
		return []any{}, nil
	}
	return nil, fmt.Errorf("unknown type %q", kind)
}

// edit sets or deletes the value at path. In lists, an index equal to the
// length appends; list items cannot be deleted.
func edit(node any, path []string, v any, del bool) error {
	key, last := path[0], len(path) == 1
	switch n := node.(type) {
	case map[string]any:
		if last {
			if del {
				delete(n, key)
			} else {
				n[key] = v
			}
			return nil
		}
		child, ok := n[key]
		if !ok {
			return fmt.Errorf("no tag %q", key)
		}
		if list, isList := child.([]any); isList && len(path) == 2 && !del && path[1] == strconv.Itoa(len(list)) {
			n[key] = append(list, v)
			return nil
		}
		return edit(child, path[1:], v, del)
	case []any:
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i >= len(n) {
			return fmt.Errorf("bad list index %q", key)
		}
		if !last {
			return edit(n[i], path[1:], v, del)
		}
		if del {
			return errors.New("deleting list items is not supported")
		}
		n[i] = v
		return nil
	}
	return fmt.Errorf("cannot go into %q", key)
}

// haste gives or removes the Haste effect on the player's own client.
// The caller holds e.mu.
func (e *Editor) haste(args []string) error {
	if e.client == nil {
		return errors.New("join through the proxy first")
	}
	pk := &packet.MobEffect{
		EntityRuntimeID: e.server.GameData().EntityRuntimeID,
		Operation:       packet.MobEffectRemove,
		EffectType:      3, // Haste
	}
	switch {
	case len(args) == 1 && args[0] == "off":
	case (len(args) == 1 || len(args) == 2) && args[0] == "on":
		level := 2
		if len(args) == 2 {
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 1 || n > 5 {
				return errors.New("level must be 1-5")
			}
			level = n
		}
		pk.Operation = packet.MobEffectAdd
		pk.Amplifier = int32(level - 1)
		pk.Duration = 20 * 60 * 60 * 10 // 10 hours in ticks
	default:
		return errors.New("usage: fastmine on [level] | fastmine off")
	}
	return e.client.WritePacket(pk)
}

var enchants = map[string]int{
	"protection": 0, "sharpness": 9, "smite": 10, "knockback": 12,
	"fire_aspect": 13, "looting": 14, "efficiency": 15, "silk_touch": 16,
	"unbreaking": 17, "fortune": 18, "power": 19, "mending": 26,
}

// enchant forces an enchantment onto a hotbar item, ignoring item type and
// level limits, and shows it on the player's client. The caller holds e.mu.
func (e *Editor) enchant(args []string) error {
	if len(args) < 2 || len(args) > 3 {
		return errors.New("usage: enchant <hotbar 1-9> <name|number> [level]")
	}
	slot, err := strconv.Atoi(args[0])
	if err != nil || slot < 1 || slot > 9 {
		return errors.New("hotbar slot must be 1-9")
	}
	id, ok := enchants[args[1]]
	if !ok {
		if id, err = strconv.Atoi(args[1]); err != nil || id < 0 || id > 32767 {
			return errors.New("unknown enchantment")
		}
	}
	level := 1
	if len(args) == 3 {
		if level, err = strconv.Atoi(args[2]); err != nil || level < 1 || level > 32767 {
			return errors.New("level must be 1-32767")
		}
	}
	ent := e.entries[fmt.Sprintf("item:0:%d", slot-1)]
	if ent == nil {
		return errors.New("no item seen in that slot (move it out and back)")
	}

	// Keep other enchantments and replace one with the same id.
	list := []any{}
	old, _ := ent.data["ench"].([]any)
	for _, v := range old {
		if m, ok := v.(map[string]any); ok && m["id"] != int16(id) {
			list = append(list, m)
		}
	}
	ent.data["ench"] = append(list, map[string]any{"id": int16(id), "lvl": int16(level)})

	d, err := clone(ent.data)
	if err != nil {
		return err
	}
	return e.client.WritePacket(ent.toPacket(d))
}
