package controller

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/SMerrony/tello"
	"github.com/sirupsen/logrus"

	"github.com/einherij/pilot/pkg/flymap"
	"github.com/einherij/pilot/pkg/navigator"
	"github.com/einherij/pilot/pkg/vector"
	"github.com/einherij/pilot/pkg/wsclient"
)

type Controller struct {
	wsClient *wsclient.Client
	drone    *tello.Tello
	flyMap   *flymap.FlyMap
	nav      *navigator.Navigator

	mu      sync.Mutex
	home    vector.V3D
	homeYaw int16
}

func New(wsClient *wsclient.Client, drone *tello.Tello, flyMap *flymap.FlyMap, nav *navigator.Navigator) *Controller {
	return &Controller{
		wsClient: wsClient,
		drone:    drone,
		flyMap:   flyMap,
		nav:      nav,
	}
}

func (h *Controller) Run(ctx context.Context) {
	logrus.Warnf("started drone controller")
	var lastCheckpoint int
	for {
		select {
		case <-ctx.Done():
			logrus.Warnf("stopped drone controller")
			return
		default:
			msg := h.wsClient.ReceiveMessage(ctx)
			switch msg.Type {
			case wsclient.MTGoto:
				h.handleGoto(msg.Content)
				continue
			case wsclient.MTCmd:
				// handled below
			default:
				continue
			}

			fd := h.drone.GetFlightData()
			var info string
			switch string(msg.Content) {
			case "Dq":
				info = "Started Turning Left"
				h.drone.TurnLeft(100)
			case "Uq":
				info = "Stopped Turning Left"
				h.drone.Hover()
			case "De":
				info = "Started Turning Right"
				h.drone.TurnRight(100)
			case "Ue":
				info = "Stopped Turning Right"
				h.drone.Hover()
			case "Dw":
				info = "Started Going Forward"
				h.drone.Forward(100)
			case "Uw":
				info = "Stopped Going Forward"
				h.drone.Hover()
			case "Ds":
				info = "Started Going Backward"
				h.drone.Backward(100)
			case "Us":
				info = "Stopped Going Backward"
				h.drone.Hover()
			case "Da":
				info = "Started Going Left"
				h.drone.Left(100)
			case "Ua":
				info = "Stopped Going Left"
				h.drone.Hover()
			case "Dd":
				info = "Started Going Right"
				h.drone.Right(100)
			case "Ud":
				info = "Stopped Going Up"
				h.drone.Hover()
			case "Dr":
				info = "Started Going Up"
				h.drone.Up(100)
			case "Ur":
				info = "Stopped Going Up"
				h.drone.Hover()
			case "Df":
				info = "Started Going Down"
				h.drone.Down(100)
			case "Uf":
				info = "Stopped Going Down"
				h.drone.Hover()
			case "Du":
				info = "Started Take Off"
				h.drone.TakeOff()
			case "Dl":
				info = "Started Land"
				h.drone.Land()
			case "Uh":
				info = "Home set"
				if err := h.drone.SetHome(); err != nil {
					logrus.Error(err)
				}
				h.mu.Lock()
				h.home = vector.V3D{
					float64(fd.MVO.PositionX),
					float64(fd.MVO.PositionY),
					float64(fd.MVO.PositionZ),
				}
				h.homeYaw = fd.IMU.Yaw
				h.mu.Unlock()
			case "U0":
				h.mu.Lock()
				home, homeYaw := h.home, h.homeYaw
				h.mu.Unlock()
				h.autoFlyTo(home, home, homeYaw)
			case "Un":
				fd := h.drone.GetFlightData()
				id := h.flyMap.AddCheckpoint(
					float64(fd.MVO.PositionX),
					float64(fd.MVO.PositionY),
					float64(fd.MVO.PositionZ),
				)
				if lastCheckpoint != 0 {
					h.flyMap.LinkCheckpoint(lastCheckpoint, id)
				}
				lastCheckpoint = id
			case "U1":
				h.flyToCheckpoint(1)
			case "U2":
				h.flyToCheckpoint(2)
			case "U3":
				h.flyToCheckpoint(3)
			case "U4":
				h.flyToCheckpoint(4)
			case "U5":
				h.flyToCheckpoint(5)
			case "U6":
				h.flyToCheckpoint(6)
			case "U7":
				h.flyToCheckpoint(7)
			case "U8":
				h.flyToCheckpoint(8)
			case "U9":
				h.flyToCheckpoint(9)
			default:
				info = string(msg.Content)
			}

			info += fmt.Sprintf(" BatPrc: %d; LgtStr: %d", fd.BatteryPercentage, fd.LightStrength)
			if fd.BatteryLow {
				info += " BatteryLow"
			}
			if fd.BatteryCritical {
				info += " BatteryCritical"
			}
			if fd.DownVisualState {
				info += " DownVisualState"
			}
			if fd.ErrorState {
				info += " ErrorState"
			}

			h.wsClient.SendMessage(wsclient.Message{
				Type:    wsclient.MTLog,
				Content: []byte("Command " + info),
			})
		}
	}
}

func (h *Controller) flyToCheckpoint(id int) {
	h.mu.Lock()
	home, homeYaw := h.home, h.homeYaw
	h.mu.Unlock()
	h.autoFlyTo(h.flyMap.GetCheckpoint(id), home, homeYaw)
}

// handleGoto processes a map click — flies drone to the clicked coordinates.
// Content format: "x,y,z" — coordinates from the map.
// Snaps to the nearest checkpoint if within 50 units.
func (h *Controller) handleGoto(content []byte) {
	coords := strings.Split(string(content), ",")
	if len(coords) < 2 {
		logrus.Warnf("goto: invalid coordinates: %s", string(content))
		return
	}

	x, err := strconv.ParseFloat(strings.TrimSpace(coords[0]), 64)
	if err != nil {
		logrus.Warnf("goto: invalid x: %s", coords[0])
		return
	}
	y, err := strconv.ParseFloat(strings.TrimSpace(coords[1]), 64)
	if err != nil {
		logrus.Warnf("goto: invalid y: %s", coords[1])
		return
	}
	var z float64
	if len(coords) >= 3 {
		z, _ = strconv.ParseFloat(strings.TrimSpace(coords[2]), 64)
	}

	target := vector.V3D{x, y, z}

	// Snap to nearest checkpoint if close enough
	const snapDistance = 50.0
	if cpID, cpPos, found := h.flyMap.FindNearestCheckpoint(target); found {
		dist := target.Distance(cpPos)
		if dist <= snapDistance {
			logrus.Infof("goto: snapped to checkpoint %d (dist=%.1f)", cpID, dist)
			target = cpPos
		}
	}

	h.mu.Lock()
	home, homeYaw := h.home, h.homeYaw
	h.mu.Unlock()

	h.wsClient.SendMessage(wsclient.Message{
		Type:    wsclient.MTLog,
		Content: []byte(fmt.Sprintf("Goto: flying to (%.1f, %.1f, %.1f)", target.X(), target.Y(), target.Z())),
	})

	h.autoFlyTo(target, home, homeYaw)
}

func (h *Controller) autoFlyTo(p vector.V3D, home vector.V3D, homeYaw int16) {
	p = p.Sub(home)
	h.wsClient.SendMessage(wsclient.Message{
		Type:    wsclient.MTLog,
		Content: []byte("Going home XY"),
	})
	doneXY, err := h.drone.AutoFlyToXY(float32(p.X()), float32(p.Y()))
	if err != nil {
		logrus.Error(err)
		return
	}
	go func() {
		<-doneXY
		h.wsClient.SendMessage(wsclient.Message{
			Type:    wsclient.MTLog,
			Content: []byte("Autoflight to XY done, Going home Yaw"),
		})
		doneYaw, err := h.drone.AutoTurnToYaw(homeYaw)
		if err != nil {
			logrus.Error(err)
			return
		}
		go func() {
			<-doneYaw
			h.wsClient.SendMessage(wsclient.Message{
				Type:    wsclient.MTLog,
				Content: []byte("Autoflight to home Yaw done, Going home Z"),
			})
			doneZ, err := h.drone.AutoFlyToHeight(int16(p.Z() / 10.))
			if err != nil {
				logrus.Error(err)
			}
			go func() {
				<-doneZ
				h.wsClient.SendMessage(wsclient.Message{
					Type:    wsclient.MTLog,
					Content: []byte("Autoflight to Z done"),
				})
			}()
		}()
	}()
}
