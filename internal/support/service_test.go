package support

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"google.golang.org/genai"
	"tomato-live/internal/orders"
	"tomato-live/internal/tracking"
)

type reader struct{ calls int }

func (r *reader) Load(_ context.Context, id, customer string) (Evidence, error) {
	if customer != "owner" || id != "bound" {
		return Evidence{}, pgx.ErrNoRows
	}
	r.calls++
	e := Evidence{Route: tracking.Route{Status: orders.Placed}}
	if r.calls > 1 {
		e.Route.Status = orders.Ready
		e.Paid = true
		e.Age = 65
	}
	return e, nil
}
func (*reader) Snapshot(_ context.Context, r tracking.Route) (tracking.Snapshot, error) {
	return r.Snapshot(nil), nil
}

func TestGeminiTools(t *testing.T) {
	for _, tc := range []struct{ name, part, source string }{
		{"where", `{"functionCall":{"name":"get_order_snapshot","args":{}}}`, "gemini"},
		{"valid", `{"functionCall":{"name":"get_delay_diagnostics","args":{}}}`, "gemini"},
		{"forged", `{"functionCall":{"name":"get_order_snapshot","args":{"order_id":"someone-else"}}}`, "fallback"},
		{"unknown", `{"functionCall":{"name":"change_status","args":{}}}`, "fallback"},
		{"text", `{"text":"Your order was delivered."}`, "fallback"},
		{"failure", "", "fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantTool, question := diagnostics, "Why is it late?"
			if tc.name == "where" {
				wantTool, question = snapshot, "Where is my order?"
			}
			if tc.name == "valid" {
				question = "What is holding up my meal?"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				for _, expected := range []string{snapshot, diagnostics, "ANY", question} {
					if !strings.Contains(string(body), expected) {
						t.Errorf("request missing %s", expected)
					}
				}
				if strings.Contains(string(body), `"bound"`) {
					t.Error("order ID leaked")
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.part == "" {
					w.WriteHeader(400)
					fmt.Fprint(w, `{"error":{"message":"test error","code":400}}`)
					return
				}
				fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[%s]}}]}`, tc.part)
			}))
			defer server.Close()
			client, err := genai.NewClient(t.Context(), &genai.ClientConfig{APIKey: "test", Backend: genai.BackendGeminiAPI, HTTPOptions: genai.HTTPOptions{BaseURL: server.URL}})
			if err != nil {
				t.Fatal(err)
			}
			r := &reader{}
			s := Service{r, r, Gemini{client, "test"}}
			a, err := s.Ask(t.Context(), "owner", "bound", question)
			if err != nil || a.Status != orders.Ready || a.Facts.Tool != wantTool || a.Facts.Source != tc.source || a.Reason != "DISPATCH_STALL" || strings.Contains(a.Text, "delivered") {
				t.Fatalf("%+v %v", a, err)
			}
		})
	}
}

type forbidden struct{}

func (forbidden) Choose(context.Context, string) (string, error) {
	panic("unauthorized model invocation")
}
func TestOwnership(t *testing.T) {
	r := &reader{}
	s := Service{r, r, forbidden{}}
	if _, err := s.Ask(t.Context(), "stranger", "bound", "where"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
}
func TestReasons(t *testing.T) {
	age := 600
	for _, tc := range []struct {
		status           orders.Status
		age              int
		assigned, online bool
		reason           string
	}{
		{orders.Placed, 0, false, false, "PAYMENT_PENDING"},
		{orders.Accepted, 1199, false, false, "NONE"},
		{orders.Accepted, 1200, false, false, "KITCHEN_DELAY"},
		{orders.Ready, 60, false, false, "DISPATCH_STALL"},
		{orders.PickedUp, 1, true, false, "RIDER_OFFLINE"},
		{orders.Ready, 600, true, true, "PICKUP_DELAY"},
		{orders.Delivered, 2000, true, false, "NONE"},
	} {
		f := Facts{Snapshot: tracking.Snapshot{Status: tc.status}, Age: tc.age, Assigned: tc.assigned}
		if tc.assigned {
			f.AssignedAge = &age
		}
		if tc.online {
			f.Lat = new(float64)
		}
		if got := classify(f); got != tc.reason {
			t.Errorf("%s got %s want %s", tc.status, got, tc.reason)
		}
	}
}
