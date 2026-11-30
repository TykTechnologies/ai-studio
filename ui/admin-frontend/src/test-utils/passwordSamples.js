// The server's table (auth/password_policy_test.go): the console must accept
// and refuse exactly what the server does. `failed` lists the rules broken,
// in the server's order (length, upper, lower, digit, special).
export const SERVER_SAMPLES = [
  // Special is any character outside [A-Za-z0-9].
  ["qweASD123_", []],
  ["qweASD123-", []],
  ["qweASD123~", []],
  ["qweASD123 ", []],
  ["qweASD123+=", []],
  ["qweASD123€", []],
  ["qweASD123é", []],
  ["qweASD123", ["special"]],
  ["abcdefghijKLMNOP0123456789", ["special"]],
  // Failure lists.
  ["Password123!", []],
  ["qwe123", ["length", "upper", "special"]],
  ["password", ["upper", "digit", "special"]],
  ["Password1", ["special"]],
  ["PASSWORD1!", ["lower"]],
  ["", ["length", "upper", "lower", "digit", "special"]],
  // Length counts characters (code points), not bytes or UTF-16 units.
  ["Aa1!ééé", ["length"]],
  ["Aa1!éééé", []],
  ["Aa1\u{1F600}\u{1F600}\u{1F600}\u{1F600}", ["length"]],
  ["Aa1\u{1F600}\u{1F600}\u{1F600}\u{1F600}\u{1F600}", []],
];

// Passwords every form must refuse (no special character) and accept.
export const NO_SPECIAL = "qweASD123";
export const COMPLIANT = "qweASD123_";
