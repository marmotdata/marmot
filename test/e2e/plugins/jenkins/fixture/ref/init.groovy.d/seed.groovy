// Seeds the end-to-end Jenkins: an admin account (admin/admin) that alone may do anything, two executors on the built-in node, an offline permanent agent, a list view and the first build of orders-etl, whose BuildTrigger then builds orders-report. The jobs themselves are the config.xml files under jobs/.
import hudson.model.ListView
import hudson.security.FullControlOnceLoggedInAuthorizationStrategy
import hudson.security.HudsonPrivateSecurityRealm
import hudson.slaves.DumbSlave
import hudson.slaves.JNLPLauncher
import hudson.slaves.RetentionStrategy
import jenkins.model.Jenkins

def jenkins = Jenkins.get()

def realm = new HudsonPrivateSecurityRealm(false)
realm.createAccount('admin', 'admin')
jenkins.setSecurityRealm(realm)
def strategy = new FullControlOnceLoggedInAuthorizationStrategy()
strategy.setAllowAnonymousRead(false)
jenkins.setAuthorizationStrategy(strategy)
jenkins.setNumExecutors(2)

if (jenkins.getNode('linux-agent-1') == null) {
  def agent = new DumbSlave('linux-agent-1', '/home/jenkins/agent', new JNLPLauncher())
  agent.setNodeDescription('Linux build agent for container builds')
  agent.setNumExecutors(3)
  agent.setLabelString('linux docker')
  agent.setRetentionStrategy(RetentionStrategy.NOOP)
  jenkins.addNode(agent)
}

if (jenkins.getView('orders') == null) {
  def view = new ListView('orders', jenkins)
  view.setDescription('Jobs that build the orders data')
  view.add(jenkins.getItem('orders-etl'))
  view.add(jenkins.getItem('orders-report'))
  jenkins.addView(view)
}

jenkins.save()

def etl = jenkins.getItem('orders-etl')
if (etl.getLastBuild() == null) {
  etl.scheduleBuild2(0)
}
