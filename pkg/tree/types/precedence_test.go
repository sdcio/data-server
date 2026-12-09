package types

import "testing"

func TestPrecedence_Compare(t *testing.T) {
	tests := []struct {
		name string
		a, b Precedence
		want int
	}{
		{name: "lower priority wins", a: Precedence{Priority: 5, Timestamp: 200, Owner: "b"}, b: Precedence{Priority: 10, Timestamp: 100, Owner: "a"}, want: -1},
		{name: "equal priority, older timestamp wins", a: Precedence{Priority: 5, Timestamp: 100, Owner: "b"}, b: Precedence{Priority: 5, Timestamp: 200, Owner: "a"}, want: -1},
		{name: "equal priority and timestamp, smaller owner wins", a: Precedence{Priority: 5, Timestamp: 100, Owner: "a"}, b: Precedence{Priority: 5, Timestamp: 100, Owner: "b"}, want: -1},
		{name: "identical", a: Precedence{Priority: 5, Timestamp: 100, Owner: "a"}, b: Precedence{Priority: 5, Timestamp: 100, Owner: "a"}, want: 0},
		{name: "any value beats LowestPrecedence", a: Precedence{Priority: 5, Timestamp: 0, Owner: "a"}, b: LowestPrecedence, want: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.a.Compare(tt.b); got != tt.want {
				t.Errorf("a.Compare(b) = %d, want %d", got, tt.want)
			}
			if got := tt.b.Compare(tt.a); got != -tt.want {
				t.Errorf("b.Compare(a) = %d, want %d", got, -tt.want)
			}
		})
	}
}
