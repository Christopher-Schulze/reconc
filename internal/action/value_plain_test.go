package action

import "testing"

func TestMarshalPlainJSONWritesOrdinaryNumbersOfEqualValue(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{`10`, `10`}, {`-100`, `-100`}, {`25`, `25`}, {`0`, `0`}, {`-0`, `0`},
		{`1e20`, `100000000000000000000`}, {`1e21`, `1e21`}, {`1e100000`, `1e100000`},
		{`0.5`, `0.5`}, {`19.99`, `19.99`}, {`-0.00012`, `-0.00012`}, {`1.2300`, `1.23`},
		{`0.0000001`, `1e-7`}, {`9007199254740993`, `9007199254740993`},
		{`1234567890123456789012345`, `1234567890123456789012345`},
		{`{"b":[1000,{"c":2.50}],"a":30}`, `{"a":30,"b":[1000,{"c":2.5}]}`},
	} {
		value, err := ParseJSON([]byte(test.input))
		if err != nil {
			t.Fatal(err)
		}
		plain, err := value.MarshalPlainJSON()
		if err != nil || string(plain) != test.want {
			t.Fatalf("plain form of %s = %s, %v; want %s", test.input, plain, err, test.want)
		}
		again, err := ParseJSON(plain)
		if err != nil || !again.Equal(value) {
			t.Fatalf("plain form %s changed the value of %s: %v", plain, test.input, err)
		}
	}
}
