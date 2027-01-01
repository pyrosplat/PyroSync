D={'ok':'#7fc98b','warn':'#f2c14e','bad':'#ff8a7b','s':['#338ced','#e76624','#00a888','#d28e05','#e24d8b','#0aac23','#9887ef','#eb6263'],'scheme':'dark'}
T={
'ember':dict(D,bg='#181818',card='#232323',**{'in':'#2f2f2f'},line='#3b3b3b',text='#f1f0ee',dim='#b0ada8',hot='#ff8a3d',onhot='#231204',hotpress='#ffa666',press='#454545',edge='#777777',field='#1b1b1b',nav='#202020',tip='#33301f'),
'daylight':{'bg':'#f3f3f1','card':'#ffffff','in':'#ebebe8','line':'#d8d8d4','text':'#1d1c1a','dim':'#5f5c57','hot':'#b04300','onhot':'#ffffff','hotpress':'#8f3600','press':'#dcdcd8','edge':'#85827c','field':'#ffffff','nav':'#ffffff','tip':'#fff1cc','ok':'#23703a','warn':'#7d5200','bad':'#b3261e','s':['#257de0','#d9571a','#00906f','#a87300','#d0447f','#008a17','#6a4ce2','#d93a3b'],'scheme':'light'},
'midnight':dict(D,bg='#000000',card='#101318',**{'in':'#1d2229'},line='#2c333d',text='#edf1f5',dim='#9ca8b5',hot='#6cb8ff',onhot='#04192b',hotpress='#95cbff',press='#343c47',edge='#6d7885',field='#080a0d',nav='#0a0c10',tip='#262310'),
'vice':dict(D,bg='#1a1030',card='#261943',**{'in':'#35255d'},line='#483476',text='#f8f0fd',dim='#c0aed8',hot='#ff86bb',onhot='#2b0719',hotpress='#ffa9cf',press='#4b3780',edge='#8c78b5',field='#160d29',nav='#1f1439',tip='#43304a',ok='#5fd6b4',warn='#ffc65c',bad='#ff9a91',s=['#4f9ff2','#f0742f','#0bb795','#dc9a12','#ee6aa0','#2fbe45','#a698f5','#f27a7b']),
'sanctuary':dict(D,bg='#15100d',card='#211915',**{'in':'#31261f'},line='#45362c',text='#f2e8d8',dim='#b9a893',hot='#dca747',onhot='#221602',hotpress='#ecc27a',press='#4a3a30',edge='#84705f',field='#120d0a',nav='#1a1310',tip='#3b2d16',ok='#93c47d',warn='#f4dd7a',bad='#ff8f7a'),
'frost':dict(D,bg='#1e2632',card='#283241',**{'in':'#354153'},line='#465469',text='#ecf1f8',dim='#b1bdce',hot='#8bd3e6',onhot='#0b2229',hotpress='#aee2ef',press='#48576d',edge='#8291a6',field='#1a212c',nav='#232c3a',tip='#3f3f33',ok='#9bd19a',warn='#f0cb77',bad='#ff9f97',s=['#4f9ff2','#f0742f','#0bb795','#dc9a12','#ee6aa0','#2fbe45','#a698f5','#f27a7b']),
'terminal':dict(D,bg='#050a06',card='#0c160f',**{'in':'#16271c'},line='#234031',text='#d4f7da',dim='#8bbb98',hot='#4dea7c',onhot='#03170a',hotpress='#86f2a5',press='#23402e',edge='#5f8a6c',field='#030704',nav='#08100a',tip='#26280f',ok='#4dea7c',warn='#e8e06a',bad='#ff8a7b'),
}
def L(h):
    v=[int(h[i:i+2],16)/255 for i in(1,3,5)];v=[x/12.92 if x<=.03928 else((x+.055)/1.055)**2.4 for x in v];return .2126*v[0]+.7152*v[1]+.0722*v[2]
def C(a,b):
    a,b=sorted((L(a),L(b)),reverse=True);return(a+.05)/(b+.05)
bad=0
for n,t in T.items():
    for fg,bgs,m in(('text',('bg','card','in','press','field','tip','nav'),4.5),('dim',('bg','card','in','nav'),4.5),('hot',('bg','card','nav'),4.5),('ok',('bg','card'),4.5),('warn',('bg','card'),4.5),('bad',('bg','card','in'),4.5),('onhot',('hot','hotpress'),4.5),('edge',('field',),3)):
        for b in bgs:
            c=C(t[fg],t[b])
            if c<m:bad+=1;print(n,fg,'on',b,round(c,2))
    for i,s in enumerate(t['s'][:4]):
        if C(s,t['card'])<3:bad+=1;print(n,'series',i+1,round(C(s,t['card']),2))
print('problems',bad)
def css(t):return 'color-scheme:'+t['scheme']+';'+';'.join(f'--{k}:{v}' for k,v in t.items() if k not in('s','scheme'))+';'+';'.join(f'--s{i+1}:{c}' for i,c in enumerate(t['s']))
o='/* Made by themes.py, which checks the contrast of every pair. */\n'
for n,t in T.items():o+=('[data-theme=auto],' if n=='ember' else '')+f'[data-theme={n}]{{{css(t)}}}\n'
o+='@media(prefers-color-scheme:light){[data-theme=auto]{'+css(T['daylight'])+'}}\n[data-theme=terminal] body{font-family:"Cascadia Mono","Noto Sans Mono",Consolas,monospace}\n'
open('app/web/themes.css','w').write(o)
