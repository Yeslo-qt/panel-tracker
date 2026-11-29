// Package notify formulates native notifications for key backend events. It is pure: no Wails,
// no OS APIs and no I/O, so the notification policy can be unit-tested without a GUI.
package notify

import (
	"fmt"
	"path/filepath"
	"strings"

	"panel-tracker/internal/core"
	"panel-tracker/internal/watcher"
)

// Level is the severity of a notification. The Windows tray shows the same icon for all of them,
// but the level is logged and makes the rules explicit.
type Level uint8

const (
	LevelInfo Level = iota
	LevelWarning
	LevelError
)

func (l Level) String() string {
	switch l {
	case LevelWarning:
		return "warning"
	case LevelError:
		return "error"
	default:
		return "info"
	}
}

// Message is a ready-to-show notification.
type Message struct {
	Title string
	Body  string
	Level Level
}

const appTitle = "Panel Tracker"

// FromPanel maps a PostgreSQL event to a notification. Routine changes (panel edits, successful
// file moves, status back to the inbox) are deliberately silent: only milestones and failures
// interrupt the user.
func FromPanel(ev core.Event) (Message, bool) {
	switch ev.Kind {
	case core.EventStatusChanged:
		switch ev.To {
		case core.StatusSentToClient:
			return Message{Title: "Отправлено клиенту", Body: fmt.Sprintf("Панель %s отправлена клиенту.", panel(ev.PanelID)), Level: LevelInfo}, true
		case core.StatusReadyToSend:
			return Message{Title: "Готово к отправке", Body: fmt.Sprintf("Панель %s готова к отправке.", panel(ev.PanelID)), Level: LevelInfo}, true
		case core.StatusProblem:
			return Message{Title: "Проблема с панелью", Body: fmt.Sprintf("Панель %s переведена в «Проблема».", panel(ev.PanelID)), Level: LevelWarning}, true
		}
	case core.EventDispatch:
		state, detail := split(ev.Message)
		switch core.DispatchStatus(state) {
		case core.DispatchSent:
			return Message{Title: "Письмо отправлено", Body: fmt.Sprintf("Панель %s: письмо принято почтовым сервисом.", panel(ev.PanelID)), Level: LevelInfo}, true
		case core.DispatchFailed:
			return Message{Title: "Ошибка отправки", Body: withDetail(fmt.Sprintf("Панель %s: письмо не отправлено.", panel(ev.PanelID)), detail), Level: LevelError}, true
		case core.DispatchUnconfirmed:
			return Message{Title: "Отправка не подтверждена", Body: withDetail(fmt.Sprintf("Панель %s: проверьте почту.", panel(ev.PanelID)), detail), Level: LevelWarning}, true
		}
	case core.EventFSState:
		if ev.FSState == core.FSFailed {
			return Message{Title: "Ошибка синхронизации файлов", Body: withDetail(fmt.Sprintf("Панель %s: файлы не перемещены.", panel(ev.PanelID)), ev.FSError), Level: LevelError}, true
		}
	case core.EventResync:
		// The listener emits resync after it reconnects and had missed events. Notifications
		// are not queued while the connection is down, so this is the only reliable DB signal.
		return Message{Title: "Связь с базой данных", Body: "Соединение восстановлено, список панелей перезагружен.", Level: LevelWarning}, true
	case core.EventIntake:
		outcome := intakeOutcome(ev.Message)
		if outcome == "failed" || outcome == "rejected" {
			return Message{Title: "Ошибка импорта файла", Body: withDetail(ev.Message, ""), Level: LevelWarning}, true
		}
	}
	return Message{}, false
}

// FromWatcher maps a file-system event to a notification. New panels are silent; duplicate
// prints and watcher errors are not.
func FromWatcher(ev watcher.Event) (Message, bool) {
	switch ev.Type {
	case watcher.EventDuplicate:
		name := filepath.Base(ev.Path)
		body := fmt.Sprintf("%s: файл с этим номером уже есть (%s).", panel(ev.PanelID), name)
		if ev.Identical {
			body = fmt.Sprintf("%s: такой же файл уже есть (%s).", panel(ev.PanelID), name)
		}
		return Message{Title: "Дубликат чертежа", Body: body, Level: LevelWarning}, true
	case watcher.EventError:
		body := strings.TrimSpace(ev.Message)
		if body == "" {
			body = "Ошибка отслеживания файлов."
		}
		return Message{Title: appTitle, Body: body, Level: LevelError}, true
	}
	return Message{}, false
}

func panel(id string) string {
	if strings.TrimSpace(id) == "" {
		return "без номера"
	}
	return id
}

// split reads the "state: detail" shape produced by the dispatches trigger.
func split(s string) (state, detail string) {
	state, detail, _ = strings.Cut(s, ":")
	return strings.ToLower(strings.TrimSpace(state)), strings.TrimSpace(detail)
}

// intakeOutcome reads the "name: outcome (detail)" shape produced by the intake trigger.
func intakeOutcome(s string) string {
	_, rest, ok := strings.Cut(s, ": ")
	if !ok {
		return ""
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(fields[0])
}

func withDetail(body, detail string) string {
	if detail == "" {
		return body
	}
	return body + " " + detail
}
