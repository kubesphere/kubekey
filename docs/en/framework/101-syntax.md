# Template Syntax

Expressions in tasks and templates follow [Go template](https://pkg.go.dev/text/template) conventions, with [Sprig](https://github.com/Masterminds/sprig) function extensions.

## Custom Functions

### toYaml

Converts a variable to a YAML string. Optional parameter is the number of indentation spaces.

```yaml
{{ .yaml_variable | toYaml }}
```

### fromYaml

Parses a YAML string into a variable.

```yaml
{{ .yaml_string | fromYaml }}
```

### ipInCIDR

Returns all IP addresses (as an array) within the CIDR range. Use `index` to pick a specific address (for example the CoreDNS service IP). This enumerates every address, so for membership checks on large ranges (e.g. /18 or IPv6 /56) prefer `cidrContains`.

```yaml
{{ index (.cni.service_cidr | ipInCIDR) 2 }}
```

### cidrContains

Reports whether an IP falls inside a comma-separated list of CIDRs, returning a boolean. Backed by `net.IPNet.Contains`, so it does not enumerate addresses and stays cheap on large ranges.

```yaml
{{ cidrContains .cidr_variable .ip_address }}
```

### ipFamily

Returns the address family of an IP or IP_CIDR. Values: `Invalid`, `IPv4`, `IPv6`.

```yaml
{{ .ip | ipFamily }}
```

### pow

Power operation.

```yaml
# 2 to the power of 3, i.e., 2 ** 3
{{ 2 | pow 3 }}
```

### subtractList

Array difference: returns a new list containing elements that exist in the first argument but not in the second.

```yaml
{{ .b | subtractList .a }}
```

### fileExist

Checks if a file exists at the given path.

```yaml
{{ .file_path | fileExists }}
```
