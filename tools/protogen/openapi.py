"""OpenAPI 3.1 projection of the compiled protobuf descriptor set."""

import json
import re
from pathlib import Path

from google.protobuf.descriptor_pb2 import FieldDescriptorProto as Field


def ref(category, name):
    return {"$ref": f"#/components/{category}/{name}"}


def unique(obj, key, value):
    if key in obj and obj[key] != value:
        raise ValueError(f"inconsistent {key}")
    obj[key] = value


def merge(obj, options):
    if options.description:
        obj["description"] = options.description
    if options.rules:
        for key, value in json.loads(options.rules).items():
            if key == "properties":
                for n, v in value.items():
                    unique(obj.setdefault(key, {}), n, v)
            elif key in ("type", "items") and key in obj:
                raise ValueError(f"schema rules cannot override {key}")
            elif key != "allOf" or "allOf" not in obj:
                unique(obj, key, value)
    return obj


class Contract:
    def __init__(self, files, opts, http):
        self.opts = opts
        self.messages = {}
        self.enums = {}
        self.component_types = {}
        self.methods = []
        self.schemas = {}
        self.parameters = {}
        self.docs = {}
        for source in sorted(Path("api/openapi").glob("*.json")):
            doc = json.loads(source.read_text())
            if source.stem == "document":
                self.doc = doc
                self.components = doc["components"]
                if (
                    "paths" in doc
                    or "schemas" in self.components
                    or "parameters" in self.components
                ):
                    raise ValueError("define paths, schemas and parameters in Proto")
            else:
                for oid, notes in doc.items():
                    if oid in self.docs:
                        raise ValueError(f"duplicate notes: {oid}")
                    self.docs[oid] = notes
        for file in files:
            for rule in file.options.Extensions[opts.constraint]:
                unique(self.schemas, rule.name, json.loads(rule.rules))
            for msg in file.message_type:
                self.index("." + file.package, msg)
            for svc in file.service:
                for method in svc.method:
                    if not method.options.HasExtension(http.http):
                        if (file.package, svc.name, method.name) != (
                            "aster.identity.v1",
                            "Identity",
                            "Authenticate",
                        ):
                            raise ValueError("unbound RPC " + method.name)
                        continue
                    rule = method.options.Extensions[http.http]
                    option = method.options.Extensions[opts.operation]
                    self.methods.append((file, svc, method, rule, option))

    def index(self, parent, msg):
        name = parent + "." + msg.name
        self.messages[name] = msg
        if msg.options.Extensions[self.opts.model].component:
            if msg.name in self.component_types:
                raise ValueError("duplicate schema " + msg.name)
            self.component_types[msg.name] = msg
        for child in msg.nested_type:
            self.index(name, child)
        for enum in msg.enum_type:
            self.enums[name + "." + enum.name] = enum

    def single(self, f):
        if f.type == Field.TYPE_MESSAGE:
            return self.schema(f.type_name)
        if f.type == Field.TYPE_ENUM:
            if f.type_name == ".google.protobuf.NullValue":
                return {"type": "null"}
            values = self.enums[f.type_name].value
            return {
                "type": "string",
                "enum": [
                    v.options.Extensions[self.opts.spelling] for v in values if v.number
                ],
            }
        return {
            "type": {
                Field.TYPE_BOOL: "boolean",
                Field.TYPE_STRING: "string",
                Field.TYPE_BYTES: "string",
                Field.TYPE_INT64: "integer",
                Field.TYPE_DOUBLE: "number",
            }[f.type]
        }

    def field(self, f):
        x = f.options.Extensions[self.opts.member]
        if f.label == Field.LABEL_REPEATED:
            msg = self.messages.get(f.type_name)
            if msg and msg.options.map_entry:
                schema = {"type": "object"}
                if not x.open_object:
                    schema["additionalProperties"] = {
                        **self.single(msg.field[1]),
                        **json.loads(x.item_rules or "{}"),
                    }
            else:
                schema = {
                    "type": "array",
                    "items": {**self.single(f), **json.loads(x.item_rules or "{}")},
                }
        elif x.alias:
            model = self.component_types.get(x.alias)
            if not model or model.field[0].type != f.type:
                raise ValueError("wrong scalar alias " + x.alias)
            schema = ref("schemas", x.alias)
        else:
            schema = self.single(f)
        if x.nullable:
            schema["type"] = [schema["type"], "null"]
        if x.implicit_type:
            schema.pop("type")
        return merge(schema, x)

    def schema(self, key, definition=False):
        msg = self.messages[key]
        x = msg.options.Extensions[self.opts.model]
        if x.component and not definition:
            return ref("schemas", msg.name)
        if x.layout == self.opts.VALUE:
            result = self.field(msg.field[0])
        elif x.layout in (self.opts.ONE_OF, self.opts.ANY_OF, self.opts.TYPE_SET):
            name = {
                self.opts.ONE_OF: "oneOf",
                self.opts.ANY_OF: "anyOf",
                self.opts.TYPE_SET: "type",
            }[x.layout]
            cases = [self.field(f) for f in msg.field]
            result = {name: [a["type"] for a in cases] if name == "type" else cases}
        else:
            result = {} if x.implicit_object else {"type": "object"}
            props = {}
            required = []
            composition = {}
            conditional = {}
            for f in msg.field:
                meta = f.options.Extensions[self.opts.member]
                part = self.field(f)
                if meta.conditional:
                    cases = part.get("oneOf", [])
                    if len(cases) != 2:
                        raise ValueError("conditional field needs then/else variants")
                    conditional[f.json_name] = cases
                elif meta.base:
                    result.update(part)
                elif meta.all_of:
                    composition[meta.all_of] = part
                else:
                    props[f.json_name] = part
                if meta.required:
                    required.append((meta.required, f.json_name))
            if composition:
                items = json.loads(x.rules or "{}").get("allOf", [])
                for pos, value in sorted(composition.items()):
                    if pos > len(items) + 1:
                        raise ValueError("bad allOf order in " + key)
                    items.insert(pos - 1, value)
                result["allOf"] = items
            if required:
                result["required"] = [field for _, field in sorted(required)]
            if props:
                result["properties"] = props
            merge(result, x)
            if bool(conditional) != x.HasField("condition"):
                raise ValueError("incomplete conditional in " + key)
            if conditional:
                discriminator = x.condition.field
                if discriminator not in props:
                    raise ValueError("unknown conditional discriminator in " + key)
                selector = {discriminator: {"const": x.condition.equals}}
                rule = {"if": {"properties": selector}}
                for name, cases in conditional.items():
                    for branch, case in zip(("then", "else"), cases, strict=True):
                        members = rule.setdefault(branch, {}).setdefault(
                            "properties", {}
                        )
                        members[name] = case
                result.setdefault("allOf", []).append(rule)
            return result
        return merge(result, x)

    def parameter(self, f):
        p = f.options.Extensions[self.opts.member].parameter
        obj = {
            "name": f.json_name,
            "in": p.Location.Name(p.location).lower(),
            "schema": self.field(f),
        }
        for k in ("required", "explode"):
            if p.HasField(k):
                obj[k] = getattr(p, k)
        for k in ("description", "style"):
            if getattr(p, k):
                obj[k] = getattr(p, k)
        if p.reference:
            unique(self.parameters, p.reference, obj)
            return ref("parameters", p.reference)
        return obj

    def bind(self, entry, path, method, rule, x):
        notes = self.docs.pop(x.id)
        if "operationId" in notes or (not rule.body and "requestBody" in notes):
            raise ValueError(f"documentation cannot override RPC fields on {x.id}")
        op = {"operationId": x.id, **notes}
        if not set(op) <= {
            "operationId",
            "tags",
            "summary",
            "description",
            "security",
            "responses",
            "success",
            "requestBody",
        }:
            raise ValueError("unexpected documentation key for " + x.id)
        path_params = []
        shared = []
        local = []
        inputs = self.messages[method.input_type].field
        if rule.body and rule.body not in [f.name for f in inputs]:
            raise ValueError(f"invalid body on {x.id}")
        for f in inputs:
            m = f.options.Extensions[self.opts.member]
            if f.name == rule.body:
                if x.request_component:
                    if (
                        self.messages[f.type_name]
                        .options.Extensions[self.opts.model]
                        .request_component
                        != x.request_component
                    ):
                        raise ValueError("wrong request component on " + x.id)
                    op["requestBody"] = ref("requestBodies", x.request_component)
                else:
                    body = op.setdefault("requestBody", {})
                    body["required"] = not x.optional_body
                    media = body.setdefault("content", {}).setdefault(
                        x.request_media or "application/json", {}
                    )
                    unique(media, "schema", self.field(f))
            elif m.HasField("parameter"):
                if m.parameter.location == self.opts.Parameter.PATH:
                    path_params.append(f.name)
                (shared if m.parameter.path_item else local).append(self.parameter(f))
            else:
                raise ValueError("unbound field " + x.id + "." + f.name)
        if sorted(path_params) != sorted(re.findall(r"{([^}]+)}", path)):
            raise ValueError("wrong path parameters on " + x.id)
        if shared:
            unique(entry, "parameters", shared)
        if local:
            op["parameters"] = local
        if x.response_component:
            success = ref("responses", x.response_component)
            media = self.components["responses"][x.response_component]["content"][
                "application/json"
            ]
            unique(media, "schema", self.schema(method.output_type))
        else:
            success = op.pop("success")
            if method.output_type == ".google.api.HttpBody":
                for representation in x.response_media:
                    mt = representation.media_type
                    schema = {"type": "string"}
                    if representation.binary:
                        schema["format"] = "binary"
                    success.setdefault("content", {})[mt] = {"schema": schema}
            elif method.output_type != ".google.protobuf.Empty":
                media = success.setdefault("content", {}).setdefault(
                    "application/json", {}
                )
                unique(media, "schema", self.schema(method.output_type))
        extra = op.pop("responses", {})
        if str(x.status) in extra:
            raise ValueError("duplicate success code " + x.id)
        op["responses"] = {str(x.status): success, **extra}
        return op

    def render(self):
        for key, msg in self.messages.items():
            x = msg.options.Extensions[self.opts.model]
            if x.component:
                unique(self.schemas, msg.name, self.schema(key, True))
            for kind, name in (
                ("requestBodies", x.request_component),
                ("responses", x.response_component),
            ):
                if name:
                    unique(
                        self.components[kind][name]["content"]["application/json"],
                        "schema",
                        self.schema(key),
                    )
        paths = {}
        for file, svc, method, rule, x in self.methods:
            verb = rule.WhichOneof("pattern")
            path = getattr(rule, verb)
            entry = paths.setdefault(path, {})
            if verb in entry or rule.additional_bindings:
                raise ValueError(f"duplicate path {verb} {path}")
            entry[verb] = self.bind(entry, path, method, rule, x)
        if self.docs:
            raise ValueError("orphan notes " + str(self.docs.keys()))
        self.components["parameters"] = self.parameters
        self.components["schemas"] = self.schemas
        components = self.doc.pop("components")
        return {**self.doc, "paths": paths, "components": components}
