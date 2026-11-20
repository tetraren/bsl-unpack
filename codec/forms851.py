"""Translate generated 8.5 panels into the layout understood by the XML reader."""
import re
from v8unpack.json_container_decoder import JsonContainerDecoder

ITEM_CLASS = "02023637-7868-4a5f-8576-835a76e0c9ba"
ROOT_PANELS = {"-2": "ФормаВерхняяКоманднаяПанель", "-3": "ФормаНижняяКоманднаяПанель", "-4":"ФормаFABCommandBar"}


def decode(data):
    # Some compilers put the whole object on one line. Keep quoted BSL and
    # doubled quotes intact, including braces and commas inside literals.
    src=data.decode("utf-8-sig")
    stack=[[]]
    position=0
    for token in re.finditer(r'"(?:[^"]|"")*"|[{} ,]|[^{}," ]+',src):
        if token.start()!=position:
            raise ValueError("Повреждена строка в данных формы")
        position=token.end()
        value=token.group().strip()
        if value=="{":
            child=[]
            stack[-1].append(child)
            stack.append(child)
        elif value=="}":
            if len(stack)==1:
                raise ValueError("Лишняя скобка в данных формы")
            stack.pop()
        elif value and value!=",":
            stack[-1].append(value)
    if len(stack)!=1 or position!=len(src):
        raise ValueError("Неполная форма")
    return stack[0]


def encode(nodes):
    return JsonContainerDecoder().encode_root_object(nodes).encode("utf-8")


def default_panel(node, kind):
    if (isinstance(node,list) and len(node)==30 and
            node[2:6]==["1","0","1",["0",["0",['"B"',"1"],"0"]]]):
        node=node[:4]+["0"]+node[6:]
    bag = ["0","1","0","1"] if kind=="10" else ["1","0","1","0"]
    return (isinstance(node,list) and len(node)==29 and node[0]=="22"
            and isinstance(node[1],list) and len(node[1])==2 and node[1][1]==ITEM_CLASS
            and node[2:6]==["1","0","0",kind] and isinstance(node[6],str)
            and node[7:]==[["1","0"],["1","0"],"0","1","0","0","0","2","2",
                ["4","4",["0"],"4"],["8","3","0","1","100"],["0","0","0"],"1",
                bag,"0","1","0","0","0","3","3","0"])


def normalize(data):
    nodes=decode(data)
    changed=False
    def visit(node):
        nonlocal changed
        if not isinstance(node,list):
            return
        if node and node[0]=="48" and len(node)>15:
            panel=node[-11]
            if default_panel(panel,"10"):
                name=panel[7] if len(panel)==30 else panel[6]
                if any(isinstance(s,str) and s.endswith('"') and name==s[:-1]+'ПанельДействийВыделенныхСтрок"' for s in node[:11]):
                    panel[1]=["0"]
                    changed=True
        if node and node[0]=="59":
            # Enabled default top/bottom/FAB command bars each insert a record after their flag.
            rev=next((i for i in range(max(0,len(node)-18),len(node)) if node[i]==["59","0"]),None)
            if rev is not None:
                tail=node[rev+2:]
                for j in range(len(tail)-1,0,-1):
                    bar=tail[j]
                    if default_panel(bar,"9") and ROOT_PANELS.get(bar[1][0])==bar[6].strip('"') and tail[j-1]=="1":
                        tail[j-1:j+1]=["0"]
                        changed=True
                if len(tail)!=12:
                    raise ValueError("Неподдерживаемый вариант панелей формы 8.5")
                node[rev+2:]=tail
        for child in node:
            visit(child)
    for root in nodes:
        visit(root)
    return encode(nodes) if changed else None
