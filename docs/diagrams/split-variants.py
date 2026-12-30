#!/usr/bin/env python3
"""Split a .drawio file holding two stacked copies of a diagram into two files.

The upper copy is the dark-mode variant, the lower copy the light-mode variant.
Usage: split-variants.py SRC.drawio CUT_Y DARK.drawio LIGHT.drawio
CUT_Y is a y coordinate between the two copies. Vertices are assigned by their
centre, edges by their source/target (or first point).
"""
import sys,copy,xml.etree.ElementTree as ET
src,cut,outtop,outbot=sys.argv[1],float(sys.argv[2]),sys.argv[3],sys.argv[4]
tree=ET.parse(src); root=tree.getroot().find('.//root')
cells={c.get('id'):c for c in root}
def y(c):
    g=c.find('mxGeometry')
    if g is None: return None
    if g.get('relative')!='1':
        return float(g.get('y') or 0)+float(g.get('height') or 0)/2
    return None
def half(c):
    v=y(c)
    if v is not None: return v<cut
    for k in ('source','target'):
        if c.get(k) in cells:
            h=half(cells[c.get(k)])
            if h is not None: return h
    for p in c.iter('mxPoint'):
        return float(p.get('y') or 0)<cut
    return None
cls={}
for c in root:
    if c.get('parent') in ('0',None): continue
    h=half(c)
    if h is None: sys.exit('unclassified '+c.get('id'))
    cls[c.get('id')]=h
for out,keep in ((outtop,True),(outbot,False)):
    t=copy.deepcopy(tree); r=t.getroot().find('.//root')
    for c in list(r):
        if c.get('id') in cls and cls[c.get('id')]!=keep: r.remove(c)
    t.write(out,encoding='unicode')
print(src, 'top', sum(cls.values()), 'bottom', len(cls)-sum(cls.values()))
